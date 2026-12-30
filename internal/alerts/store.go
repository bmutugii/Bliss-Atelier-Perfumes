package alerts

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalidEmail            = errors.New("a valid email address is required")
	ErrInvalidUnsubscribeToken = errors.New("invalid or expired unsubscribe link")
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
	ClaimToken     string
}

const defaultEmailClaimTTL = 2 * time.Minute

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
	if _, spErr := tx.Exec(ctx, `SAVEPOINT restock_insert`); spErr != nil {
		return nil, false, fmt.Errorf("alerts: create savepoint: %w", spErr)
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO public.restock_subscription (id, product_id, user_id, email, status)
		VALUES ($1, $2, $3, $4, 'active')
		RETURNING created_at
	`, sub.ID, sub.ProductID, nullableUser, sub.Email).Scan(&sub.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if _, rbErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT restock_insert`); rbErr != nil {
				return nil, false, fmt.Errorf("alerts: rollback savepoint: %w", rbErr)
			}
			var dup Subscription
			var dupUserID *string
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
					&dup.ID,
					&dup.ProductID,
					&dupUserID,
					&dup.Email,
					&dup.Status,
					&dup.CreatedAt,
					&dup.NotifiedAt,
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
					&dup.ID,
					&dup.ProductID,
					&dup.Email,
					&dup.Status,
					&dup.CreatedAt,
					&dup.NotifiedAt,
				)
			}
			if err == nil {
				if userID != "" {
					if dupUserID == nil || *dupUserID == "" {
						if _, updErr := tx.Exec(ctx, `UPDATE public.restock_subscription SET user_id = $1 WHERE id = $2`, userID, dup.ID); updErr != nil {
							return nil, false, fmt.Errorf("alerts: link concurrent user subscription: %w", updErr)
						}
						dup.UserID = userID
					} else {
						dup.UserID = *dupUserID
					}
				} else {
					dup.UserID = ""
				}
				dup.ProductName = productName
				dup.ProductSlug = productSlug
				dup.Available = false
				if commitErr := tx.Commit(ctx); commitErr != nil {
					return nil, false, fmt.Errorf("alerts: commit concurrent subscription: %w", commitErr)
				}
				return &dup, false, nil
			}
		}
		return nil, false, fmt.Errorf("alerts: insert subscription: %w", err)
	}
	if _, relErr := tx.Exec(ctx, `RELEASE SAVEPOINT restock_insert`); relErr != nil {
		return nil, false, fmt.Errorf("alerts: release savepoint: %w", relErr)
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
		SET status = 'cancelled', claim_token = NULL, claimed_until = NULL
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
			  AND (rs.claimed_until IS NULL OR rs.claimed_until <= now())
			  AND ($1::boolean OR (rs.user_id IS NOT NULL AND rs.notified_at IS NULL))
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
	return s.dispatchSignedInRestock(ctx, productID, productName, false)
}

func (s *Store) dispatchSignedInRestock(ctx context.Context, productID, productName string, keepActiveForEmail bool) ([]NotifiedSubscriber, error) {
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

	var rows pgx.Rows
	if keepActiveForEmail {
		rows, err = tx.Query(ctx, `
			UPDATE public.restock_subscription
			SET notified_at = now()
			WHERE product_id = $1 AND status = 'active' AND user_id IS NOT NULL AND notified_at IS NULL
			RETURNING id, user_id, email
		`, productID)
	} else {
		rows, err = tx.Query(ctx, `
			UPDATE public.restock_subscription
			SET status = 'notified', notified_at = now(), claim_token = NULL, claimed_until = NULL
			WHERE product_id = $1 AND status = 'active' AND user_id IS NOT NULL
			RETURNING id, user_id, email
		`, productID)
	}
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

func (s *Store) ClaimEmailRestock(ctx context.Context, productID string, ttl time.Duration) ([]NotifiedSubscriber, error) {
	if s == nil || s.Pool == nil {
		return nil, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	if productID == "" {
		return nil, ErrProductNotFound
	}
	if ttl <= 0 {
		ttl = defaultEmailClaimTTL
	}
	token := randomID("clm_")
	until := time.Now().UTC().Add(ttl)
	rows, err := s.Pool.Query(ctx, `
		UPDATE public.restock_subscription
		SET claim_token = $2, claimed_until = $3
		WHERE product_id = $1
		  AND status = 'active'
		  AND email_sent_at IS NULL
		  AND (claimed_until IS NULL OR claimed_until <= now())
		RETURNING id, coalesce(user_id, ''), email, claim_token
	`, productID, token, until)
	if err != nil {
		return nil, fmt.Errorf("alerts: claim email subscribers: %w", err)
	}
	defer rows.Close()
	var claimed []NotifiedSubscriber
	for rows.Next() {
		var sub NotifiedSubscriber
		if err := rows.Scan(&sub.SubscriptionID, &sub.UserID, &sub.Email, &sub.ClaimToken); err != nil {
			return nil, fmt.Errorf("alerts: scan claimed email subscriber: %w", err)
		}
		claimed = append(claimed, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts: iterate claimed email subscribers: %w", err)
	}
	return claimed, nil
}

func (s *Store) ClaimGuestRestock(ctx context.Context, productID string) ([]NotifiedSubscriber, error) {
	if s == nil || s.Pool == nil {
		return nil, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	if productID == "" {
		return nil, ErrProductNotFound
	}
	token := randomID("clm_")
	until := time.Now().UTC().Add(defaultEmailClaimTTL)
	rows, err := s.Pool.Query(ctx, `
		UPDATE public.restock_subscription
		SET claim_token = $2, claimed_until = $3
		WHERE product_id = $1
		  AND status = 'active'
		  AND user_id IS NULL
		  AND email_sent_at IS NULL
		  AND (claimed_until IS NULL OR claimed_until <= now())
		RETURNING id, email, claim_token
	`, productID, token, until)
	if err != nil {
		return nil, fmt.Errorf("alerts: claim guest subscribers: %w", err)
	}
	defer rows.Close()
	var claimed []NotifiedSubscriber
	for rows.Next() {
		var sub NotifiedSubscriber
		if err := rows.Scan(&sub.SubscriptionID, &sub.Email, &sub.ClaimToken); err != nil {
			return nil, fmt.Errorf("alerts: scan claimed guest subscriber: %w", err)
		}
		claimed = append(claimed, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts: iterate claimed guest subscribers: %w", err)
	}
	return claimed, nil
}

func (s *Store) CompleteEmailClaim(ctx context.Context, subscriptionID, claimToken string) error {
	if s == nil || s.Pool == nil {
		return ErrUnavailable
	}
	subscriptionID = strings.TrimSpace(subscriptionID)
	claimToken = strings.TrimSpace(claimToken)
	if subscriptionID == "" || claimToken == "" {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `
		UPDATE public.restock_subscription
		SET status = 'notified',
			notified_at = coalesce(notified_at, now()),
			email_sent_at = now(),
			claim_token = NULL,
			claimed_until = NULL
		WHERE id = $1 AND claim_token = $2 AND status = 'active'
	`, subscriptionID, claimToken); err != nil {
		return fmt.Errorf("alerts: complete email claim: %w", err)
	}
	return nil
}

func (s *Store) ReleaseEmailClaim(ctx context.Context, subscriptionID, claimToken string) error {
	if s == nil || s.Pool == nil {
		return ErrUnavailable
	}
	subscriptionID = strings.TrimSpace(subscriptionID)
	claimToken = strings.TrimSpace(claimToken)
	if subscriptionID == "" || claimToken == "" {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `
		UPDATE public.restock_subscription
		SET claim_token = NULL, claimed_until = NULL
		WHERE id = $1 AND claim_token = $2 AND status = 'active'
	`, subscriptionID, claimToken); err != nil {
		return fmt.Errorf("alerts: release email claim: %w", err)
	}
	return nil
}

func (s *Store) ReleaseGuestClaim(ctx context.Context, subscriptionID string) error {
	if s == nil || s.Pool == nil {
		return ErrUnavailable
	}
	subscriptionID = strings.TrimSpace(subscriptionID)
	if subscriptionID == "" {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `
		UPDATE public.restock_subscription
		SET claim_token = NULL, claimed_until = NULL
		WHERE id = $1 AND status = 'active' AND user_id IS NULL
	`, subscriptionID); err != nil {
		return fmt.Errorf("alerts: release guest claim: %w", err)
	}
	return nil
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
		SET status = 'notified',
			notified_at = coalesce(notified_at, now()),
			email_sent_at = coalesce(email_sent_at, now()),
			claim_token = NULL,
			claimed_until = NULL
		WHERE id = $1 AND status = 'active'
	`, subscriptionID); err != nil {
		return fmt.Errorf("alerts: mark subscription notified: %w", err)
	}
	return nil
}

func DeriveTokenSecret(explicitSecret, fallbackSeed string) string {
	if s := strings.TrimSpace(explicitSecret); s != "" {
		return s
	}
	seed := strings.TrimSpace(fallbackSeed)
	if seed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("bliss-restock-unsubscribe-v1|" + seed))
	return hex.EncodeToString(sum[:])
}

func UnsubscribeToken(secret, subscriptionID, productID, email string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" || subscriptionID == "" || productID == "" || email == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(subscriptionID + "|" + productID + "|" + strings.ToLower(strings.TrimSpace(email))))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func VerifyUnsubscribeToken(secret, subscriptionID, productID, email, token string) bool {
	expected := UnsubscribeToken(secret, subscriptionID, productID, email)
	if expected == "" || strings.TrimSpace(token) == "" {
		return false
	}
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(token)))
}

func BuildUnsubscribeURL(publicSiteURL, secret, subscriptionID, productID, email string) string {
	site := strings.TrimRight(strings.TrimSpace(publicSiteURL), "/")
	token := UnsubscribeToken(secret, subscriptionID, productID, email)
	if site == "" || token == "" {
		return ""
	}
	q := url.Values{}
	q.Set("id", subscriptionID)
	q.Set("token", token)
	return site + "/api/alerts/restock/unsubscribe?" + q.Encode()
}

func (s *Store) VerifyUnsubscribeLink(ctx context.Context, subscriptionID, token, secret string) (string, bool, error) {
	if s == nil || s.Pool == nil {
		return "", false, ErrUnavailable
	}
	subscriptionID = strings.TrimSpace(subscriptionID)
	token = strings.TrimSpace(token)
	secret = strings.TrimSpace(secret)
	if subscriptionID == "" || token == "" || secret == "" {
		return "", false, ErrInvalidUnsubscribeToken
	}

	var productID, productName, email, status string
	err := s.Pool.QueryRow(ctx, `
		SELECT rs.product_id, coalesce(p.name, rs.product_id), rs.email, rs.status
		FROM public.restock_subscription rs
		LEFT JOIN public.catalog_product p ON p.id = rs.product_id
		WHERE rs.id = $1
	`, subscriptionID).Scan(&productID, &productName, &email, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrInvalidUnsubscribeToken
	}
	if err != nil {
		return "", false, fmt.Errorf("alerts: verify unsubscribe link: %w", err)
	}
	if !VerifyUnsubscribeToken(secret, subscriptionID, productID, email, token) {
		return "", false, ErrInvalidUnsubscribeToken
	}
	return productName, status == "active", nil
}

func (s *Store) UnsubscribeByToken(ctx context.Context, subscriptionID, token, secret string) (bool, error) {
	if s == nil || s.Pool == nil {
		return false, ErrUnavailable
	}
	subscriptionID = strings.TrimSpace(subscriptionID)
	token = strings.TrimSpace(token)
	secret = strings.TrimSpace(secret)
	if subscriptionID == "" || token == "" || secret == "" {
		return false, ErrInvalidUnsubscribeToken
	}

	var productID, email, status string
	err := s.Pool.QueryRow(ctx, `
		SELECT product_id, email, status
		FROM public.restock_subscription
		WHERE id = $1
	`, subscriptionID).Scan(&productID, &email, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrInvalidUnsubscribeToken
	}
	if err != nil {
		return false, fmt.Errorf("alerts: lookup subscription: %w", err)
	}
	if !VerifyUnsubscribeToken(secret, subscriptionID, productID, email, token) {
		return false, ErrInvalidUnsubscribeToken
	}
	if status != "active" {
		return false, nil
	}
	tag, err := s.Pool.Exec(ctx, `
		UPDATE public.restock_subscription
		SET status = 'cancelled', claim_token = NULL, claimed_until = NULL
		WHERE id = $1 AND status = 'active'
	`, subscriptionID)
	if err != nil {
		return false, fmt.Errorf("alerts: cancel guest subscription: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Store) DispatchRestock(ctx context.Context, productID, productName, productSlug string) ([]NotifiedSubscriber, error) {
	return s.DispatchSignedInRestock(ctx, productID, productName, productSlug)
}

func (s *Store) ProcessProductRestock(ctx context.Context, mailer Mailer, publicSiteURL, tokenSecret, productID, productName, productSlug string) (int, int, error) {
	if s == nil || s.Pool == nil {
		return 0, 0, ErrUnavailable
	}
	productID = strings.TrimSpace(productID)
	if productID == "" {
		return 0, 0, ErrProductNotFound
	}

	available, err := s.IsProductAvailable(ctx, productID)
	if err != nil {
		return 0, 0, err
	}
	if !available {
		return 0, 0, nil
	}

	signedIn, err := s.dispatchSignedInRestock(ctx, productID, productName, mailer != nil)
	if err != nil {
		return 0, 0, err
	}

	var claimedEmails []NotifiedSubscriber
	if mailer != nil {
		claimedEmails, err = s.ClaimEmailRestock(ctx, productID, defaultEmailClaimTTL)
		if err != nil {
			return len(signedIn), 0, err
		}
	}

	siteURL := strings.TrimRight(strings.TrimSpace(publicSiteURL), "/")
	productURL := ""
	if siteURL != "" && productSlug != "" {
		productURL = siteURL + "/products/" + productSlug
	}

	emailsSent := 0
	guestsNotified := 0
	for _, sub := range claimedEmails {
		unsubURL := BuildUnsubscribeURL(siteURL, tokenSecret, sub.SubscriptionID, productID, sub.Email)
		sendCtx, cancelSend := context.WithTimeout(ctx, 20*time.Second)
		mailErr := mailer.SendRestockAlert(sendCtx, sub.Email, productName, productURL, unsubURL)
		cancelSend()
		if mailErr != nil {
			releaseCtx, cancelRelease := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.ReleaseEmailClaim(releaseCtx, sub.SubscriptionID, sub.ClaimToken)
			cancelRelease()
			continue
		}
		completeCtx, cancelComplete := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.CompleteEmailClaim(completeCtx, sub.SubscriptionID, sub.ClaimToken)
		cancelComplete()
		emailsSent++
		if sub.UserID == "" {
			guestsNotified++
		}
	}

	return len(signedIn) + guestsNotified, emailsSent, nil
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
