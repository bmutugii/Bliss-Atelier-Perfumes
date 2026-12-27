package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/alerts"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/auth"
)

type AlertsService interface {
	Subscribe(ctx context.Context, productID, userID, email string) (*alerts.Subscription, bool, error)
	Unsubscribe(ctx context.Context, userID, productID string) (bool, error)
	ListAccountAlerts(ctx context.Context, userID string) (*alerts.AccountAlerts, error)
	MarkNotificationRead(ctx context.Context, userID, notificationID string) (bool, error)
	MarkAllRead(ctx context.Context, userID string) (int64, error)
}

func registerAlertsRoutes(
	mux *http.ServeMux,
	store AlertsService,
	authService *auth.Service,
	checker *TrustedProxyChecker,
	limiter Limiter,
	timeout time.Duration,
) {
	if store == nil {
		return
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
					if email == "" {
						email = strings.TrimSpace(user.Email)
					}
				}
			}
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
		respond(w, code, map[string]any{
			"status":       statusText,
			"subscription": sub,
		})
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
		mux.HandleFunc("POST "+prefix+"/alerts/restock", handleSubscribe)
		mux.HandleFunc("GET "+prefix+"/account/alerts", handleList)
		mux.HandleFunc("DELETE "+prefix+"/account/alerts/subscriptions/{productId}", handleUnsubscribe)
		mux.HandleFunc("POST "+prefix+"/account/alerts/notifications/{id}/read", handleMarkRead)
		mux.HandleFunc("POST "+prefix+"/account/alerts/notifications/read-all", handleMarkAllRead)
	}
}
