package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/alerts"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/auth"
)

type stubAlertsService struct {
	subs          map[string]*alerts.Subscription
	notifications []alerts.Notification
	inStock       map[string]bool
	validProducts map[string]bool
}

func newStubAlertsService() *stubAlertsService {
	return &stubAlertsService{
		subs:          map[string]*alerts.Subscription{},
		inStock:       map[string]bool{"p2": true},
		validProducts: map[string]bool{"p1": true, "p2": true},
		notifications: []alerts.Notification{
			{
				ID:          "ntf_1",
				UserID:      "u1",
				ProductID:   "p1",
				ProductName: "Oud Royale",
				ProductSlug: "oud-royale",
				Kind:        "restock",
				Title:       "Oud Royale is back in stock",
				Message:     "Oud Royale is available again at Bliss Atelier Perfumes.",
				CreatedAt:   time.Now().UTC(),
			},
		},
	}
}

func (s *stubAlertsService) Subscribe(_ context.Context, productID, userID, rawEmail string) (*alerts.Subscription, bool, error) {
	email, err := alerts.NormalizeEmail(rawEmail)
	if err != nil {
		return nil, false, err
	}
	if !s.validProducts[productID] {
		return nil, false, alerts.ErrProductNotFound
	}
	if s.inStock[productID] {
		return nil, false, alerts.ErrProductAlreadyAvailable
	}
	key := productID + ":" + email
	if existing, ok := s.subs[key]; ok {
		return existing, false, nil
	}
	sub := &alerts.Subscription{
		ID:        "sub_1",
		ProductID: productID,
		UserID:    userID,
		Email:     email,
		Status:    "active",
		CreatedAt: time.Now().UTC(),
	}
	s.subs[key] = sub
	return sub, true, nil
}

func (s *stubAlertsService) Unsubscribe(_ context.Context, userID, productID string) (bool, error) {
	for k, sub := range s.subs {
		if sub.UserID == userID && sub.ProductID == productID {
			delete(s.subs, k)
			return true, nil
		}
	}
	return false, nil
}

func (s *stubAlertsService) VerifyUnsubscribeLink(_ context.Context, subscriptionID, token, secret string) (string, bool, error) {
	for _, sub := range s.subs {
		if sub.ID == subscriptionID {
			if !alerts.VerifyUnsubscribeToken(secret, sub.ID, sub.ProductID, sub.Email, token) {
				return "", false, alerts.ErrInvalidUnsubscribeToken
			}
			return "Oud Royale", sub.Status == "active", nil
		}
	}
	return "", false, alerts.ErrInvalidUnsubscribeToken
}

func (s *stubAlertsService) UnsubscribeByToken(_ context.Context, subscriptionID, token, secret string) (bool, error) {
	for k, sub := range s.subs {
		if sub.ID == subscriptionID {
			if !alerts.VerifyUnsubscribeToken(secret, sub.ID, sub.ProductID, sub.Email, token) {
				return false, alerts.ErrInvalidUnsubscribeToken
			}
			delete(s.subs, k)
			return true, nil
		}
	}
	return false, alerts.ErrInvalidUnsubscribeToken
}

func (s *stubAlertsService) ListAccountAlerts(_ context.Context, userID string) (*alerts.AccountAlerts, error) {
	out := &alerts.AccountAlerts{
		Subscriptions: []alerts.Subscription{},
		Notifications: []alerts.Notification{},
	}
	for _, sub := range s.subs {
		if sub.UserID == userID {
			out.Subscriptions = append(out.Subscriptions, *sub)
		}
	}
	for _, n := range s.notifications {
		if n.UserID == userID {
			out.Notifications = append(out.Notifications, n)
			if n.ReadAt == nil {
				out.UnreadCount++
			}
		}
	}
	return out, nil
}

func (s *stubAlertsService) MarkNotificationRead(_ context.Context, userID, notificationID string) (bool, error) {
	now := time.Now().UTC()
	for i := range s.notifications {
		if s.notifications[i].ID == notificationID && s.notifications[i].UserID == userID && s.notifications[i].ReadAt == nil {
			s.notifications[i].ReadAt = &now
			return true, nil
		}
	}
	return false, nil
}

func (s *stubAlertsService) MarkAllRead(_ context.Context, userID string) (int64, error) {
	now := time.Now().UTC()
	var count int64
	for i := range s.notifications {
		if s.notifications[i].UserID == userID && s.notifications[i].ReadAt == nil {
			s.notifications[i].ReadAt = &now
			count++
		}
	}
	return count, nil
}

func TestAlertsRoutes_GuestAndAuthenticatedFlows(t *testing.T) {
	authStore := newTestAuthStore()
	authSvc := auth.NewService(authStore, auth.NewMockOIDCVerifier())
	u := &auth.User{ID: "u1", GoogleSub: "sub-u1", Email: "customer@example.com", Name: "Customer", Role: auth.RoleCustomer, IsActive: true}
	authStore.users[u.ID] = u
	rawToken := "test-alerts-session-token"
	csrfSecret := "test-alerts-csrf-secret"
	csrfToken := auth.GenerateCSRFToken(csrfSecret)
	now := time.Now().UTC()
	authStore.sessions[auth.HashToken(rawToken)] = &auth.UserSession{
		ID:           "ses_alerts_1",
		UserID:       u.ID,
		TokenHash:    auth.HashToken(rawToken),
		CSRFSecret:   csrfSecret,
		CreatedAt:    now,
		LastSeenAt:   now,
		ExpiresAt:    now.Add(time.Hour),
		MaxExpiresAt: now.Add(2 * time.Hour),
	}

	alertsSvc := newStubAlertsService()
	tokenSecret := "test-alerts-token-secret"
	apiDisabled := New("127.0.0.1:0", 5*time.Second, nil, authSvc, alertsSvc, AlertsConfig{EmailEnabled: false, TokenSecret: tokenSecret})
	hDisabled := apiDisabled.Handler()

	recCapDisabled := httptest.NewRecorder()
	hDisabled.ServeHTTP(recCapDisabled, httptest.NewRequest(http.MethodGet, "/api/alerts/capabilities", nil))
	if recCapDisabled.Code != http.StatusOK {
		t.Fatalf("expected 200 for capabilities, got %d", recCapDisabled.Code)
	}
	var capDisabled struct {
		EmailEnabled bool `json:"email_enabled"`
	}
	if err := json.Unmarshal(recCapDisabled.Body.Bytes(), &capDisabled); err != nil || capDisabled.EmailEnabled {
		t.Fatalf("expected email_enabled=false, got %+v err=%v", capDisabled, err)
	}

	recGuestDisabled := httptest.NewRecorder()
	hDisabled.ServeHTTP(recGuestDisabled, httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"guest@example.com"}`)))
	if recGuestDisabled.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for guest subscribe when email delivery is disabled, got %d body=%s", recGuestDisabled.Code, recGuestDisabled.Body.String())
	}

	api := New("127.0.0.1:0", 5*time.Second, nil, authSvc, alertsSvc, AlertsConfig{EmailEnabled: true, TokenSecret: tokenSecret})
	h := api.Handler()

	recCapEnabled := httptest.NewRecorder()
	h.ServeHTTP(recCapEnabled, httptest.NewRequest(http.MethodGet, "/api/alerts/capabilities", nil))
	var capEnabled struct {
		EmailEnabled bool `json:"email_enabled"`
	}
	if err := json.Unmarshal(recCapEnabled.Body.Bytes(), &capEnabled); err != nil || !capEnabled.EmailEnabled {
		t.Fatalf("expected email_enabled=true, got %+v err=%v", capEnabled, err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"guest@example.com"}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for guest subscribe, got %d body=%s", rec.Code, rec.Body.String())
	}
	var guestCreatedResp struct {
		Subscription     alerts.Subscription `json:"subscription"`
		UnsubscribeToken string              `json:"unsubscribe_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &guestCreatedResp); err != nil {
		t.Fatalf("decode guest subscribe response: %v", err)
	}
	if guestCreatedResp.UnsubscribeToken == "" {
		t.Fatalf("expected unsubscribe_token on initial guest 201, got body=%s", rec.Body.String())
	}

	recDup := httptest.NewRecorder()
	reqDup := httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"guest@example.com"}`))
	h.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusOK {
		t.Fatalf("expected 200 for duplicate subscribe, got %d", recDup.Code)
	}
	var guestDupResp struct {
		UnsubscribeToken string `json:"unsubscribe_token"`
	}
	if err := json.Unmarshal(recDup.Body.Bytes(), &guestDupResp); err != nil {
		t.Fatalf("decode duplicate response: %v", err)
	}
	if guestDupResp.UnsubscribeToken != "" {
		t.Fatalf("expected duplicate guest 200 not to leak unsubscribe_token, got %q", guestDupResp.UnsubscribeToken)
	}

	recBadUnsub := httptest.NewRecorder()
	h.ServeHTTP(recBadUnsub, httptest.NewRequest(http.MethodPost, "/api/alerts/restock/unsubscribe", bytes.NewBufferString(`{"subscription_id":"sub_1","token":"bad"}`)))
	if recBadUnsub.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid guest unsubscribe token, got %d", recBadUnsub.Code)
	}

	recGuestUnsub := httptest.NewRecorder()
	h.ServeHTTP(recGuestUnsub, httptest.NewRequest(http.MethodPost, "/api/alerts/restock/unsubscribe", bytes.NewBufferString(`{"subscription_id":"`+guestCreatedResp.Subscription.ID+`","token":"`+guestCreatedResp.UnsubscribeToken+`"}`)))
	if recGuestUnsub.Code != http.StatusOK {
		t.Fatalf("expected 200 for guest POST unsubscribe, got %d body=%s", recGuestUnsub.Code, recGuestUnsub.Body.String())
	}

	recGuest2 := httptest.NewRecorder()
	h.ServeHTTP(recGuest2, httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"guest2@example.com"}`)))
	if recGuest2.Code != http.StatusCreated {
		t.Fatalf("expected 201 for guest2 subscribe, got %d", recGuest2.Code)
	}
	var guest2Resp struct {
		Subscription     alerts.Subscription `json:"subscription"`
		UnsubscribeToken string              `json:"unsubscribe_token"`
	}
	_ = json.Unmarshal(recGuest2.Body.Bytes(), &guest2Resp)
	recGuestGetUnsub := httptest.NewRecorder()
	h.ServeHTTP(recGuestGetUnsub, httptest.NewRequest(http.MethodGet, "/api/alerts/restock/unsubscribe?id="+guest2Resp.Subscription.ID+"&token="+guest2Resp.UnsubscribeToken, nil))
	if recGuestGetUnsub.Code != http.StatusOK || !strings.Contains(recGuestGetUnsub.Body.String(), `<form method="POST" action="/api/alerts/restock/unsubscribe">`) {
		t.Fatalf("expected 200 confirmation form on GET unsubscribe link, got %d body=%s", recGuestGetUnsub.Code, recGuestGetUnsub.Body.String())
	}
	if _, stillPresent := alertsSvc.subs["p1:guest2@example.com"]; !stillPresent {
		t.Fatal("expected GET unsubscribe link not to cancel subscription")
	}

	formVals := url.Values{}
	formVals.Set("subscription_id", guest2Resp.Subscription.ID)
	formVals.Set("token", guest2Resp.UnsubscribeToken)
	reqFormUnsub := httptest.NewRequest(http.MethodPost, "/api/alerts/restock/unsubscribe", strings.NewReader(formVals.Encode()))
	reqFormUnsub.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recFormUnsub := httptest.NewRecorder()
	h.ServeHTTP(recFormUnsub, reqFormUnsub)
	if recFormUnsub.Code != http.StatusOK || !strings.Contains(recFormUnsub.Body.String(), "Restock alert cancelled") {
		t.Fatalf("expected 200 HTML confirmation on form POST unsubscribe, got %d body=%s", recFormUnsub.Code, recFormUnsub.Body.String())
	}
	if _, stillPresent := alertsSvc.subs["p1:guest2@example.com"]; stillPresent {
		t.Fatal("expected form POST unsubscribe to cancel subscription")
	}

	recGuest3 := httptest.NewRecorder()
	h.ServeHTTP(recGuest3, httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"guest3@example.com"}`)))
	var guest3Resp struct {
		Subscription     alerts.Subscription `json:"subscription"`
		UnsubscribeToken string              `json:"unsubscribe_token"`
	}
	_ = json.Unmarshal(recGuest3.Body.Bytes(), &guest3Resp)
	reqOneClick := httptest.NewRequest(http.MethodPost, "/api/alerts/restock/unsubscribe?id="+guest3Resp.Subscription.ID+"&token="+guest3Resp.UnsubscribeToken, strings.NewReader("List-Unsubscribe=One-Click"))
	reqOneClick.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recOneClick := httptest.NewRecorder()
	h.ServeHTTP(recOneClick, reqOneClick)
	if recOneClick.Code != http.StatusOK {
		t.Fatalf("expected 200 for RFC 8058 one-click POST unsubscribe, got %d body=%s", recOneClick.Code, recOneClick.Body.String())
	}
	if _, stillPresent := alertsSvc.subs["p1:guest3@example.com"]; stillPresent {
		t.Fatal("expected RFC 8058 one-click POST to cancel subscription")
	}

	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"invalid"}`))
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid email, got %d", recBad.Code)
	}

	recInStock := httptest.NewRecorder()
	reqInStock := httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p2","email":"guest@example.com"}`))
	h.ServeHTTP(recInStock, reqInStock)
	if recInStock.Code != http.StatusConflict {
		t.Fatalf("expected 409 for already in stock product, got %d", recInStock.Code)
	}

	recUnauth := httptest.NewRecorder()
	h.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/api/account/alerts", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated alerts list, got %d", recUnauth.Code)
	}

	recNoCSRF := httptest.NewRecorder()
	reqNoCSRF := httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1"}`))
	reqNoCSRF.AddCookie(&http.Cookie{Name: "bliss_session", Value: rawToken})
	h.ServeHTTP(recNoCSRF, reqNoCSRF)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when authenticated subscribe misses CSRF, got %d", recNoCSRF.Code)
	}

	recAuthSub := httptest.NewRecorder()
	reqAuthSub := httptest.NewRequest(http.MethodPost, "/api/alerts/restock", bytes.NewBufferString(`{"product_id":"p1","email":"other@example.com"}`))
	reqAuthSub.AddCookie(&http.Cookie{Name: "bliss_session", Value: rawToken})
	reqAuthSub.Header.Set("X-CSRF-Token", csrfToken)
	h.ServeHTTP(recAuthSub, reqAuthSub)
	if recAuthSub.Code != http.StatusCreated {
		t.Fatalf("expected 201 for authenticated subscribe using account email, got %d body=%s", recAuthSub.Code, recAuthSub.Body.String())
	}
	var authSubResp struct {
		Subscription alerts.Subscription `json:"subscription"`
	}
	if err := json.Unmarshal(recAuthSub.Body.Bytes(), &authSubResp); err != nil {
		t.Fatalf("decode auth subscribe response: %v", err)
	}
	if authSubResp.Subscription.Email != "customer@example.com" {
		t.Fatalf("expected authenticated subscribe to ignore spoofed email and use account email, got %q", authSubResp.Subscription.Email)
	}

	recList := httptest.NewRecorder()
	reqList := httptest.NewRequest(http.MethodGet, "/api/account/alerts", nil)
	reqList.AddCookie(&http.Cookie{Name: "bliss_session", Value: rawToken})
	h.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated alerts list, got %d", recList.Code)
	}
	var payload alerts.AccountAlerts
	if err := json.Unmarshal(recList.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode alerts list: %v", err)
	}
	if len(payload.Subscriptions) != 1 || len(payload.Notifications) != 1 || payload.UnreadCount != 1 {
		t.Fatalf("unexpected account alerts payload: %+v", payload)
	}

	recRead := httptest.NewRecorder()
	reqRead := httptest.NewRequest(http.MethodPost, "/api/account/alerts/notifications/ntf_1/read", bytes.NewBufferString(`{}`))
	reqRead.AddCookie(&http.Cookie{Name: "bliss_session", Value: rawToken})
	reqRead.Header.Set("X-CSRF-Token", csrfToken)
	h.ServeHTTP(recRead, reqRead)
	if recRead.Code != http.StatusOK {
		t.Fatalf("expected 200 for mark read, got %d", recRead.Code)
	}

	recUnsub := httptest.NewRecorder()
	reqUnsub := httptest.NewRequest(http.MethodDelete, "/api/account/alerts/subscriptions/p1", nil)
	reqUnsub.AddCookie(&http.Cookie{Name: "bliss_session", Value: rawToken})
	reqUnsub.Header.Set("X-CSRF-Token", csrfToken)
	h.ServeHTTP(recUnsub, reqUnsub)
	if recUnsub.Code != http.StatusOK {
		t.Fatalf("expected 200 for unsubscribe, got %d", recUnsub.Code)
	}
}
