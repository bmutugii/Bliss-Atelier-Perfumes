package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/alerts"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/auth"
)

type AlertsConfig struct {
	EmailEnabled bool
	TokenSecret  string
}

type AlertsService interface {
	Subscribe(ctx context.Context, productID, userID, email string) (*alerts.Subscription, bool, error)
	Unsubscribe(ctx context.Context, userID, productID string) (bool, error)
	VerifyUnsubscribeLink(ctx context.Context, subscriptionID, token, secret string) (string, bool, error)
	UnsubscribeByToken(ctx context.Context, subscriptionID, token, secret string) (bool, error)
	ListAccountAlerts(ctx context.Context, userID string) (*alerts.AccountAlerts, error)
	MarkNotificationRead(ctx context.Context, userID, notificationID string) (bool, error)
	MarkAllRead(ctx context.Context, userID string) (int64, error)
}

func registerAlertsRoutes(
	mux *http.ServeMux,
	store AlertsService,
	cfg AlertsConfig,
	authService *auth.Service,
	checker *TrustedProxyChecker,
	limiter Limiter,
	timeout time.Duration,
) {
	if store == nil {
		return
	}

	handleCapabilities := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, map[string]any{
			"email_enabled": cfg.EmailEnabled,
		})
	}

	requireAuthed := func(w http.ResponseWriter, r *http.Request, requireCSRF bool) (*auth.User, bool) {
		if authService == nil {
			respond(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return nil, false
		}
		user, ses, err := AuthenticateRequest(r.Context(), r, authService, checker)
		if err != nil || user == nil || ses == nil {
			respond(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return nil, false
		}
		RefreshSessionCookie(w, r, ses)
		if requireCSRF && !RequireCSRF(r, ses) {
			respond(w, http.StatusForbidden, map[string]string{"error": "invalid csrf token"})
			return nil, false
		}
		return user, true
	}

	handleSubscribe := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ip := SafeClientIP(r, checker)
		if limiter != nil && !limiter.Allow(r.Context(), ip) {
			w.Header().Set("Retry-After", "60")
			respond(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests"})
			return
		}

		var req struct {
			ProductID string `json:"product_id"`
			Email     string `json:"email"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			respond(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
			return
		}

		var userID string
		email := strings.TrimSpace(req.Email)
		if authService != nil {
			if _, cookieErr := r.Cookie("bliss_session"); cookieErr == nil {
				user, ses, authErr := AuthenticateRequest(r.Context(), r, authService, checker)
				if authErr == nil && user != nil && ses != nil {
					RefreshSessionCookie(w, r, ses)
					if !RequireCSRF(r, ses) {
						respond(w, http.StatusForbidden, map[string]string{"error": "invalid csrf token"})
						return
					}
					userID = user.ID
					email = strings.TrimSpace(user.Email)
				}
			}
		}

		if userID == "" && !cfg.EmailEnabled {
			respond(w, http.StatusServiceUnavailable, map[string]string{
				"error": "guest email restock alerts require email delivery; sign in with Google for in-app alerts",
			})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		sub, created, err := store.Subscribe(ctx, req.ProductID, userID, email)
		if err != nil {
			switch {
			case errors.Is(err, alerts.ErrInvalidEmail):
				respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			case errors.Is(err, alerts.ErrProductNotFound):
				respond(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			case errors.Is(err, alerts.ErrProductAlreadyAvailable):
				respond(w, http.StatusConflict, map[string]string{"error": err.Error()})
			default:
				slog.ErrorContext(ctx, "restock_subscribe_failed", "reason", err.Error())
				respond(w, http.StatusInternalServerError, map[string]string{"error": "could not save restock alert"})
			}
			return
		}

		statusText := "already_subscribed"
		code := http.StatusOK
		if created {
			statusText = "subscribed"
			code = http.StatusCreated
		}
		resp := map[string]any{
			"status":       statusText,
			"subscription": sub,
		}
		if userID == "" && created && cfg.TokenSecret != "" {
			if tok := alerts.UnsubscribeToken(cfg.TokenSecret, sub.ID, sub.ProductID, sub.Email); tok != "" {
				resp["unsubscribe_token"] = tok
			}
		}
		respond(w, code, resp)
	}

	handleGuestUnsubscribePOST := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ip := SafeClientIP(r, checker)
		if limiter != nil && !limiter.Allow(r.Context(), ip) {
			w.Header().Set("Retry-After", "60")
			respond(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests"})
			return
		}

		contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		wantsJSON := strings.Contains(r.Header.Get("Accept"), "application/json") || strings.HasPrefix(contentType, "application/json")

		var subID, token string
		if strings.HasPrefix(contentType, "application/x-www-form-urlencoded") || strings.HasPrefix(contentType, "multipart/form-data") {
			if err := r.ParseForm(); err != nil {
				respond(w, http.StatusBadRequest, map[string]string{"error": "invalid form payload"})
				return
			}
			subID = strings.TrimSpace(r.PostFormValue("subscription_id"))
			if subID == "" {
				subID = strings.TrimSpace(r.URL.Query().Get("id"))
			}
			token = strings.TrimSpace(r.PostFormValue("token"))
			if token == "" {
				token = strings.TrimSpace(r.URL.Query().Get("token"))
			}
		} else if strings.TrimSpace(r.URL.Query().Get("id")) != "" && strings.TrimSpace(r.URL.Query().Get("token")) != "" && !strings.HasPrefix(contentType, "application/json") {
			subID = strings.TrimSpace(r.URL.Query().Get("id"))
			token = strings.TrimSpace(r.URL.Query().Get("token"))
		} else {
			wantsJSON = true
			var req struct {
				SubscriptionID string `json:"subscription_id"`
				Token          string `json:"token"`
			}
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				respond(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
				return
			}
			subID = strings.TrimSpace(req.SubscriptionID)
			token = strings.TrimSpace(req.Token)
		}

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		cancelled, err := store.UnsubscribeByToken(ctx, subID, token, cfg.TokenSecret)
		if err != nil {
			if errors.Is(err, alerts.ErrInvalidUnsubscribeToken) {
				if wantsJSON {
					respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Invalid Unsubscribe Link</title></head><body><h1>Invalid or expired unsubscribe link</h1><p><a href="/">Return to Bliss Atelier Perfumes</a></p></body></html>`))
				return
			}
			slog.ErrorContext(ctx, "guest_restock_unsubscribe_failed", "reason", err.Error())
			respond(w, http.StatusInternalServerError, map[string]string{"error": "could not cancel restock alert"})
			return
		}
		if wantsJSON {
			respond(w, http.StatusOK, map[string]any{"cancelled": cancelled})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Restock Alert Cancelled</title></head><body><h1>Restock alert cancelled</h1><p>You will not receive further restock alerts for this fragrance.</p><p><a href="/">Return to Bliss Atelier Perfumes</a></p></body></html>`))
	}

	handleGuestUnsubscribeGET := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ip := SafeClientIP(r, checker)
		if limiter != nil && !limiter.Allow(r.Context(), ip) {
			w.Header().Set("Retry-After", "60")
			respond(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests"})
			return
		}
		subID := strings.TrimSpace(r.URL.Query().Get("id"))
		token := strings.TrimSpace(r.URL.Query().Get("token"))
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		productName, active, err := store.VerifyUnsubscribeLink(ctx, subID, token, cfg.TokenSecret)
		if err != nil {
			if errors.Is(err, alerts.ErrInvalidUnsubscribeToken) {
				if strings.Contains(r.Header.Get("Accept"), "application/json") {
					respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Invalid Unsubscribe Link</title></head><body><h1>Invalid or expired unsubscribe link</h1><p><a href="/">Return to Bliss Atelier Perfumes</a></p></body></html>`))
				return
			}
			slog.ErrorContext(ctx, "guest_restock_unsubscribe_get_failed", "reason", err.Error())
			respond(w, http.StatusInternalServerError, map[string]string{"error": "could not verify unsubscribe link"})
			return
		}
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			respond(w, http.StatusOK, map[string]any{
				"active":       active,
				"product_name": productName,
			})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		safeName := html.EscapeString(productName)
		if !active {
			_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Restock Alert</title></head><body><h1>Restock alert already inactive</h1><p>No active restock alert remains for ` + safeName + `.</p><p><a href="/">Return to Bliss Atelier Perfumes</a></p></body></html>`))
			return
		}
		safeID := html.EscapeString(subID)
		safeToken := html.EscapeString(token)
		_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Confirm Unsubscribe</title></head><body><h1>Cancel restock alert</h1><p>Confirm that you want to stop restock alerts for ` + safeName + `.</p><form method="POST" action="/api/alerts/restock/unsubscribe"><input type="hidden" name="subscription_id" value="` + safeID + `"><input type="hidden" name="token" value="` + safeToken + `"><button type="submit">Confirm unsubscribe</button></form><p><a href="/">Return to Bliss Atelier Perfumes</a></p></body></html>`))
	}

	handleList := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, ok := requireAuthed(w, r, false)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		data, err := store.ListAccountAlerts(ctx, user.ID)
		if err != nil {
			slog.ErrorContext(ctx, "account_alerts_list_failed", "reason", err.Error())
			respond(w, http.StatusInternalServerError, map[string]string{"error": "could not load alerts"})
			return
		}
		respond(w, http.StatusOK, data)
	}

	handleUnsubscribe := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, ok := requireAuthed(w, r, true)
		if !ok {
			return
		}
		productID := strings.TrimSpace(r.PathValue("productId"))
		if productID == "" {
			respond(w, http.StatusBadRequest, map[string]string{"error": "product_id is required"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		removed, err := store.Unsubscribe(ctx, user.ID, productID)
		if err != nil {
			slog.ErrorContext(ctx, "restock_unsubscribe_failed", "reason", err.Error())
			respond(w, http.StatusInternalServerError, map[string]string{"error": "could not remove subscription"})
			return
		}
		respond(w, http.StatusOK, map[string]any{"removed": removed})
	}

	handleMarkRead := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, ok := requireAuthed(w, r, true)
		if !ok {
			return
		}
		notifID := strings.TrimSpace(r.PathValue("id"))
		if notifID == "" {
			respond(w, http.StatusBadRequest, map[string]string{"error": "notification id is required"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		marked, err := store.MarkNotificationRead(ctx, user.ID, notifID)
		if err != nil {
			slog.ErrorContext(ctx, "notification_mark_read_failed", "reason", err.Error())
			respond(w, http.StatusInternalServerError, map[string]string{"error": "could not update notification"})
			return
		}
		respond(w, http.StatusOK, map[string]any{"marked": marked})
	}

	handleMarkAllRead := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, ok := requireAuthed(w, r, true)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		count, err := store.MarkAllRead(ctx, user.ID)
		if err != nil {
			slog.ErrorContext(ctx, "notification_mark_all_read_failed", "reason", err.Error())
			respond(w, http.StatusInternalServerError, map[string]string{"error": "could not update notifications"})
			return
		}
		respond(w, http.StatusOK, map[string]any{"marked": count})
	}

	for _, prefix := range []string{"", "/api"} {
		mux.HandleFunc("GET "+prefix+"/alerts/capabilities", handleCapabilities)
		mux.HandleFunc("POST "+prefix+"/alerts/restock", handleSubscribe)
		mux.HandleFunc("POST "+prefix+"/alerts/restock/unsubscribe", handleGuestUnsubscribePOST)
		mux.HandleFunc("GET "+prefix+"/alerts/restock/unsubscribe", handleGuestUnsubscribeGET)
		mux.HandleFunc("GET "+prefix+"/account/alerts", handleList)
		mux.HandleFunc("DELETE "+prefix+"/account/alerts/subscriptions/{productId}", handleUnsubscribe)
		mux.HandleFunc("POST "+prefix+"/account/alerts/notifications/{id}/read", handleMarkRead)
		mux.HandleFunc("POST "+prefix+"/account/alerts/notifications/read-all", handleMarkAllRead)
	}
}
