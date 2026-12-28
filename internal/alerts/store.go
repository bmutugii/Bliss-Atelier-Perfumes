package alerts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalidEmail            = errors.New("a valid email address is required")
	ErrProductNotFound         = errors.New("product not found")
	ErrProductAlreadyAvailable = errors.New("product is already in stock")
	ErrUnavailable             = errors.New("alerts store unavailable")
)

type Subscription struct {
	ID          string     `json:"id"`
	ProductID   string     `json:"product_id"`
	ProductName string     `json:"product_name"`
	ProductSlug string     `json:"product_slug"`
	Available   bool       `json:"available"`
	UserID      string     `json:"user_id,omitempty"`
	Email       string     `json:"email"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	NotifiedAt  *time.Time `json:"notified_at,omitempty"`
}

type Notification struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	ProductID   string     `json:"product_id,omitempty"`
	ProductName string     `json:"product_name,omitempty"`
	ProductSlug string     `json:"product_slug,omitempty"`
	Kind        string     `json:"kind"`
	Title       string     `json:"title"`
	Message     string     `json:"message"`
	ReadAt      *time.Time `json:"read_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

type AccountAlerts struct {
	Subscriptions []Subscription `json:"subscriptions"`
	Notifications []Notification `json:"notifications"`
	UnreadCount   int            `json:"unread_count"`
}

type NotifiedSubscriber struct {
	SubscriptionID string
	UserID         string
	Email          string
}

type Store struct {
	Pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{Pool: pool}
}

func NormalizeEmail(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 254 || strings.ContainsAny(trimmed, "\r\n") {
		return "", ErrInvalidEmail
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || parsed.Address != trimmed {
		return "", ErrInvalidEmail
	}
	parts := strings.Split(trimmed, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ErrInvalidEmail
	}
	domain := parts[1]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "", ErrInvalidEmail
	}
	return strings.ToLower(trimmed), nil
}

func (s *Store) Subscribe(ctx context.Context, productID, userID, rawEmail string) (*Subscription, bool, error) {
	if s == nil || s.Pool == nil {
		return nil, false, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	userID = strings.TrimSpace(userID)
	if productID == "" {
		return nil, false, ErrProductNotFound
	}
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return nil, false, err
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	defer rollback(tx)

	var productName, productSlug string
	var available bool
	err = tx.QueryRow(ctx, `
		SELECT p.name, p.slug,
			(i.authority = 'replacement' AND coalesce(i.reconciled_until > now(), false) AND p.opened AND
			 (p.stock - coalesce((
				SELECT sum(ri.quantity)
				FROM public.stock_reservation_item ri
				JOIN public.stock_reservation r ON r.id = ri.reservation_id
				WHERE ri.product_id = p.id AND r.status = 'active' AND r.expires_at > now()
			 ), 0)) > 0)
		FROM public.catalog_product p
		CROSS JOIN public.stock_control i
		WHERE p.id = $1
	`, productID).Scan(&productName, &productSlug, &available)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, ErrProductNotFound
	}
	if err != nil {
		return nil, false, fmt.Errorf("alerts: query product: %w", err)
	}
	if available {
		return nil, false, ErrProductAlreadyAvailable
	}

	var existing Subscription
	var existingUserID *string
	if userID != "" {
		err = tx.QueryRow(ctx, `
			SELECT id, product_id, user_id, email, status, created_at, notified_at
			FROM public.restock_subscription
			WHERE product_id = $1
			  AND status = 'active'
			  AND (user_id = $3 OR (user_id IS NULL AND lower(email) = $2))
			LIMIT 1
			FOR UPDATE
		`, productID, email, userID).Scan(
			&existing.ID,
			&existing.ProductID,
			&existingUserID,
			&existing.Email,
			&existing.Status,
			&existing.CreatedAt,
			&existing.NotifiedAt,
		)
	} else {
		err = tx.QueryRow(ctx, `
			SELECT id, product_id, email, status, created_at, notified_at
			FROM public.restock_subscription
			WHERE product_id = $1
			  AND status = 'active'
			  AND lower(email) = $2
			LIMIT 1
			FOR UPDATE
		`, productID, email).Scan(
			&existing.ID,
			&existing.ProductID,
			&existing.Email,
			&existing.Status,
			&existing.CreatedAt,
			&existing.NotifiedAt,
		)
	}
	if err == nil {
		if userID != "" {
			if existingUserID == nil || *existingUserID == "" {
				if _, updErr := tx.Exec(ctx, `UPDATE public.restock_subscription SET user_id = $1 WHERE id = $2`, userID, existing.ID); updErr != nil {
					return nil, false, fmt.Errorf("alerts: link user subscription: %w", updErr)
				}
				existing.UserID = userID
			} else {
				existing.UserID = *existingUserID
			}
		} else {
			existing.UserID = ""
		}
		existing.ProductName = productName
		existing.ProductSlug = productSlug
		existing.Available = false
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return nil, false, fmt.Errorf("alerts: commit existing subscription: %w", commitErr)
		}
		return &existing, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, fmt.Errorf("alerts: check existing subscription: %w", err)
	}

	subID := randomID("sub_")
	var nullableUser *string
	if userID != "" {
		nullableUser = &userID
	}
	sub := &Subscription{
		ID:          subID,
		ProductID:   productID,
		ProductName: productName,
		ProductSlug: productSlug,
		Available:   false,
		UserID:      userID,
		Email:       email,
		Status:      "active",
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO public.restock_subscription (id, product_id, user_id, email, status)
		VALUES ($1, $2, $3, $4, 'active')
		RETURNING created_at
	`, sub.ID, sub.ProductID, nullableUser, sub.Email).Scan(&sub.CreatedAt)
	if err != nil {
		return nil, false, fmt.Errorf("alerts: insert subscription: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("alerts: commit subscription: %w", err)
	}
	return sub, true, nil
}

func (s *Store) Unsubscribe(ctx context.Context, userID, productID string) (bool, error) {
	if s == nil || s.Pool == nil {
		return false, ErrUnavailable
	}
	userID = strings.TrimSpace(userID)
	productID = strings.TrimSpace(productID)
	if userID == "" || productID == "" {
		return false, nil
	}
	tag, err := s.Pool.Exec(ctx, `
		UPDATE public.restock_subscription
		SET status = 'cancelled'
		WHERE user_id = $1 AND product_id = $2 AND status = 'active'
	`, userID, productID)
	if err != nil {
		return false, fmt.Errorf("alerts: unsubscribe: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Store) ListAccountAlerts(ctx context.Context, userID string) (*AccountAlerts, error) {
	if s == nil || s.Pool == nil {
		return nil, ErrUnavailable
	}
	userID = strings.TrimSpace(userID)
	result := &AccountAlerts{
		Subscriptions: []Subscription{},
		Notifications: []Notification{},
	}
	if userID == "" {
		return result, nil
	}

	subRows, err := s.Pool.Query(ctx, `
		SELECT rs.id, rs.product_id, p.name, p.slug,
			(i.authority = 'replacement' AND coalesce(i.reconciled_until > now(), false) AND p.opened AND
			 (p.stock - coalesce(res.reserved, 0)) > 0),
			coalesce(rs.user_id, ''), rs.email, rs.status, rs.created_at, rs.notified_at
		FROM public.restock_subscription rs
		JOIN public.catalog_product p ON p.id = rs.product_id
		CROSS JOIN public.stock_control i
		LEFT JOIN (
			SELECT ri.product_id, sum(ri.quantity) AS reserved
			FROM public.stock_reservation_item ri
			JOIN public.stock_reservation r ON r.id = ri.reservation_id
			WHERE r.status = 'active' AND r.expires_at > now()
			GROUP BY ri.product_id
		) res ON res.product_id = p.id
		WHERE rs.user_id = $1 AND rs.status = 'active'
		ORDER BY rs.created_at DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("alerts: list subscriptions: %w", err)
	}
	defer subRows.Close()
	for subRows.Next() {
		var sub Subscription
		if err := subRows.Scan(
			&sub.ID, &sub.ProductID, &sub.ProductName, &sub.ProductSlug, &sub.Available,
			&sub.UserID, &sub.Email, &sub.Status, &sub.CreatedAt, &sub.NotifiedAt,
		); err != nil {
			return nil, fmt.Errorf("alerts: scan subscription: %w", err)
		}
		result.Subscriptions = append(result.Subscriptions, sub)
	}
	if err := subRows.Err(); err != nil {
		return nil, fmt.Errorf("alerts: iterate subscriptions: %w", err)
	}

	notifRows, err := s.Pool.Query(ctx, `
		SELECT n.id, n.user_id, coalesce(n.product_id, ''), coalesce(p.name, ''), coalesce(p.slug, ''),
			n.kind, n.title, n.message, n.read_at, n.created_at
		FROM public.customer_notification n
		LEFT JOIN public.catalog_product p ON p.id = n.product_id
		WHERE n.user_id = $1
		ORDER BY n.created_at DESC
		LIMIT 25
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("alerts: list notifications: %w", err)
	}
	defer notifRows.Close()
	for notifRows.Next() {
		var n Notification
		if err := notifRows.Scan(
			&n.ID, &n.UserID, &n.ProductID, &n.ProductName, &n.ProductSlug,
			&n.Kind, &n.Title, &n.Message, &n.ReadAt, &n.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("alerts: scan notification: %w", err)
		}
		result.Notifications = append(result.Notifications, n)
	}
	if err := notifRows.Err(); err != nil {
		return nil, fmt.Errorf("alerts: iterate notifications: %w", err)
	}

	if err := s.Pool.QueryRow(ctx, `
		SELECT count(*) FROM public.customer_notification
		WHERE user_id = $1 AND read_at IS NULL
	`, userID).Scan(&result.UnreadCount); err != nil {
		return nil, fmt.Errorf("alerts: count unread: %w", err)
	}

	return result, nil
}

func (s *Store) MarkNotificationRead(ctx context.Context, userID, notificationID string) (bool, error) {
	if s == nil || s.Pool == nil {
		return false, ErrUnavailable
	}
	userID = strings.TrimSpace(userID)
	notificationID = strings.TrimSpace(notificationID)
	if userID == "" || notificationID == "" {
		return false, nil
	}
	tag, err := s.Pool.Exec(ctx, `
		UPDATE public.customer_notification
		SET read_at = now()
		WHERE id = $1 AND user_id = $2 AND read_at IS NULL
	`, notificationID, userID)
	if err != nil {
		return false, fmt.Errorf("alerts: mark notification read: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Store) MarkAllRead(ctx context.Context, userID string) (int64, error) {
	if s == nil || s.Pool == nil {
		return 0, ErrUnavailable
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return 0, nil
	}
	tag, err := s.Pool.Exec(ctx, `
		UPDATE public.customer_notification
		SET read_at = now()
		WHERE user_id = $1 AND read_at IS NULL
	`, userID)
	if err != nil {
		return 0, fmt.Errorf("alerts: mark all read: %w", err)
	}
	return tag.RowsAffected(), nil
}

type AvailableProduct struct {
	ProductID   string
	ProductName string
	ProductSlug string
}

func (s *Store) IsProductAvailable(ctx context.Context, productID string) (bool, error) {
	if s == nil || s.Pool == nil {
		return false, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	if productID == "" {
		return false, nil
	}
	var available bool
	err := s.Pool.QueryRow(ctx, `
		SELECT (i.authority = 'replacement' AND coalesce(i.reconciled_until > now(), false) AND p.opened AND
		 (p.stock - coalesce((
			SELECT sum(ri.quantity)
			FROM public.stock_reservation_item ri
			JOIN public.stock_reservation r ON r.id = ri.reservation_id
			WHERE ri.product_id = p.id AND r.status = 'active' AND r.expires_at > now()
		 ), 0)) > 0)
		FROM public.catalog_product p
		CROSS JOIN public.stock_control i
		WHERE p.id = $1
	`, productID).Scan(&available)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("alerts: check product availability: %w", err)
	}
	return available, nil
}

func (s *Store) ListAvailableRestockProducts(ctx context.Context, includeGuests bool) ([]AvailableProduct, error) {
	if s == nil || s.Pool == nil {
		return nil, ErrUnavailable
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT p.id, p.name, p.slug
		FROM public.catalog_product p
		CROSS JOIN public.stock_control i
		LEFT JOIN (
			SELECT ri.product_id, sum(ri.quantity) AS reserved
			FROM public.stock_reservation_item ri
			JOIN public.stock_reservation r ON r.id = ri.reservation_id
			WHERE r.status = 'active' AND r.expires_at > now()
			GROUP BY ri.product_id
		) res ON res.product_id = p.id
		WHERE i.authority = 'replacement'
		  AND coalesce(i.reconciled_until > now(), false)
		  AND p.opened = true
		  AND (p.stock - coalesce(res.reserved, 0)) > 0
		  AND EXISTS (
			SELECT 1 FROM public.restock_subscription rs
			WHERE rs.product_id = p.id
			  AND rs.status = 'active'
			  AND ($1::boolean OR rs.user_id IS NOT NULL)
		  )
	`, includeGuests)
	if err != nil {
		return nil, fmt.Errorf("alerts: list available restock products: %w", err)
	}
	defer rows.Close()
	var products []AvailableProduct
	for rows.Next() {
		var p AvailableProduct
		if err := rows.Scan(&p.ProductID, &p.ProductName, &p.ProductSlug); err != nil {
			return nil, fmt.Errorf("alerts: scan available restock product: %w", err)
		}
		products = append(products, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts: iterate available restock products: %w", err)
	}
	return products, nil
}

func (s *Store) DispatchSignedInRestock(ctx context.Context, productID, productName, productSlug string) ([]NotifiedSubscriber, error) {
	if s == nil || s.Pool == nil {
		return nil, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	if productID == "" {
		return nil, ErrProductNotFound
	}
	productName = strings.TrimSpace(productName)
	if productName == "" {
		productName = productID
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rollback(tx)

	rows, err := tx.Query(ctx, `
		UPDATE public.restock_subscription
		SET status = 'notified', notified_at = now()
		WHERE product_id = $1 AND status = 'active' AND user_id IS NOT NULL
		RETURNING id, user_id, email
	`, productID)
	if err != nil {
		return nil, fmt.Errorf("alerts: update signed-in restock subscriptions: %w", err)
	}
	var notified []NotifiedSubscriber
	for rows.Next() {
		var sub NotifiedSubscriber
		if err := rows.Scan(&sub.SubscriptionID, &sub.UserID, &sub.Email); err != nil {
			rows.Close()
			return nil, fmt.Errorf("alerts: scan signed-in subscriber: %w", err)
		}
		notified = append(notified, sub)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("alerts: iterate signed-in subscribers: %w", err)
	}
	rows.Close()

	title := productName + " is back in stock"
	message := productName + " is available again at Bliss Atelier Perfumes."
	seenUsers := make(map[string]struct{}, len(notified))
	for _, sub := range notified {
		if sub.UserID == "" {
			continue
		}
		if _, dup := seenUsers[sub.UserID]; dup {
			continue
		}
		seenUsers[sub.UserID] = struct{}{}
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.customer_notification (id, user_id, product_id, kind, title, message)
			VALUES ($1, $2, $3, 'restock', $4, $5)
		`, randomID("ntf_"), sub.UserID, productID, title, message); err != nil {
			return nil, fmt.Errorf("alerts: insert customer notification: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("alerts: commit signed-in restock dispatch: %w", err)
	}
	return notified, nil
}

func (s *Store) ListActiveGuestSubscribers(ctx context.Context, productID string) ([]NotifiedSubscriber, error) {
	if s == nil || s.Pool == nil {
		return nil, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	if productID == "" {
		return nil, ErrProductNotFound
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, email
		FROM public.restock_subscription
		WHERE product_id = $1 AND status = 'active' AND user_id IS NULL
		ORDER BY created_at ASC
	`, productID)
	if err != nil {
		return nil, fmt.Errorf("alerts: list active guest subscribers: %w", err)
	}
	defer rows.Close()
	var guests []NotifiedSubscriber
	for rows.Next() {
		var sub NotifiedSubscriber
		if err := rows.Scan(&sub.SubscriptionID, &sub.Email); err != nil {
			return nil, fmt.Errorf("alerts: scan guest subscriber: %w", err)
		}
		guests = append(guests, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts: iterate guest subscribers: %w", err)
	}
	return guests, nil
}

func (s *Store) MarkSubscriptionNotified(ctx context.Context, subscriptionID string) error {
	if s == nil || s.Pool == nil {
		return ErrUnavailable
	}
	subscriptionID = strings.TrimSpace(subscriptionID)
	if subscriptionID == "" {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `
		UPDATE public.restock_subscription
		SET status = 'notified', notified_at = now()
		WHERE id = $1 AND status = 'active'
	`, subscriptionID); err != nil {
		return fmt.Errorf("alerts: mark subscription notified: %w", err)
	}
	return nil
}

func (s *Store) DispatchRestock(ctx context.Context, productID, productName, productSlug string) ([]NotifiedSubscriber, error) {
	return s.DispatchSignedInRestock(ctx, productID, productName, productSlug)
}

func rollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func randomID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}
