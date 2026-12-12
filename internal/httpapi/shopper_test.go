package httpapi

import (
	"context"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/auth"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/orders"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type shopperOrderStore struct {
	*mockOrderService
	owner    string
	switched bool
}

func (s *shopperOrderStore) CustomerOwnsOrder(_ context.Context, id, user string) (bool, error) {
	return id == "owned" && user == s.owner, nil
}
func (s *shopperOrderStore) ListCustomerOrders(_ context.Context, user string, _ int) ([]orders.Order, error) {
	if user != s.owner {
		return []orders.Order{}, nil
	}
	return []orders.Order{
		{
			ID:                "owned",
			PaymentStatus:     orders.PaymentPaid,
			FulfillmentStatus: orders.FulfillmentFulfilled,
			PaymentMethod:     "mpesa",
			DeliveryOption:    "delivery",
			TotalKes:          2500,
			Items: []orders.OrderItem{
				{ProductID: "p1", ProductName: "Arabian Wood", ProductSize: "30 ml", UnitPriceKes: 2500, Quantity: 1, SubtotalKes: 2500},
			},
		},
	}, nil
}
func (s *shopperOrderStore) SwitchToPickup(_ context.Context, id string) error {
	s.switched = true
	return nil
}
func TestShopperSessionOwnershipAndCSRF(t *testing.T) {
	service, users, cookie, csrf := staffFixture(t, auth.RoleCustomer)
	var owner string
	for id := range users.users {
		owner = id
	}
	var captured orders.CreateOrderRequest
	store := &shopperOrderStore{owner: owner, mockOrderService: &mockOrderService{
		createFn: func(_ context.Context, req orders.CreateOrderRequest) (*orders.Order, error) {
			captured = req
			return &orders.Order{ID: "owned", DeliveryOption: "delivery"}, nil
		},
		statusFn: func(_ context.Context, id string) (*orders.PaymentStatusResponse, error) {
			return &orders.PaymentStatusResponse{OrderID: id, PaymentStatus: orders.PaymentPending}, nil
		},
	}}
	api := New("127.0.0.1:0", time.Second, nil, store, service)
	for _, test := range []struct {
		path, method, body, csrf string
		want                     int
	}{
		{"/api/orders/owned/payment-status", "GET", "", "", 200},
		{"/api/orders/other/payment-status", "GET", "", "", 401},
		{"/api/orders/owned/pickup", "POST", "{}", "", 403},
		{"/api/orders/owned/pickup", "POST", "{}", csrf, 200},
		{"/api/orders", "POST", `{"user_id":"forged","customerName":"Shopper","items":[{"id":"p1","quantity":1}]}`, "", 403},
		{"/api/orders", "POST", `{"user_id":"forged","customerName":"Shopper","items":[{"id":"p1","quantity":1}]}`, csrf, 201},
	} {
		req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", test.csrf)
		recorder := httptest.NewRecorder()
		api.server.Handler.ServeHTTP(recorder, req)
		if recorder.Code != test.want {
			t.Fatalf("%s %s: got %d want %d: %s", test.method, test.path, recorder.Code, test.want, recorder.Body.String())
		}
	}
	if captured.UserID != owner {
		t.Fatal("identity was not bound to authoritative session")
	}
	if !store.switched {
		t.Fatal("authorized pickup change did not run")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/orders/owned/payment-status", nil)
	req.AddCookie(cookie)
	for _, session := range users.sessions {
		session.IsRevoked = true
	}
	recorder := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(recorder, req)
	if recorder.Code != 401 {
		t.Fatal("revoked session retained customer order access")
	}
}

func TestAccountOrdersAndProfileAPI(t *testing.T) {
	service, users, cookie, csrf := staffFixture(t, auth.RoleCustomer)
	var owner string
	for id := range users.users {
		owner = id
	}
	store := &shopperOrderStore{owner: owner, mockOrderService: &mockOrderService{}}
	api := New("127.0.0.1:0", time.Second, nil, store, service)

	unauthOrders := httptest.NewRequest(http.MethodGet, "/api/account/orders", nil)
	unauthRec := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(unauthRec, unauthOrders)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/account/orders: got %d want 401", unauthRec.Code)
	}

	ordersReq := httptest.NewRequest(http.MethodGet, "/api/account/orders", nil)
	ordersReq.AddCookie(cookie)
	ordersRec := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(ordersRec, ordersReq)
	if ordersRec.Code != http.StatusOK {
		t.Fatalf("GET /api/account/orders: got %d want 200: %s", ordersRec.Code, ordersRec.Body.String())
	}
	if !strings.Contains(ordersRec.Body.String(), `"Arabian Wood"`) {
		t.Fatalf("expected customer order item in response, got %s", ordersRec.Body.String())
	}

	noCSRF := httptest.NewRequest(http.MethodPatch, "/api/account/profile", strings.NewReader(`{"name":"Amina Updated"}`))
	noCSRF.AddCookie(cookie)
	noCSRFRec := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("PATCH /api/account/profile without CSRF: got %d want 403", noCSRFRec.Code)
	}

	profReq := httptest.NewRequest(http.MethodPatch, "/api/account/profile", strings.NewReader(`{"name":"Amina Updated"}`))
	profReq.AddCookie(cookie)
	profReq.Header.Set("X-CSRF-Token", csrf)
	profRec := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(profRec, profReq)
	if profRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/account/profile: got %d want 200: %s", profRec.Code, profRec.Body.String())
	}
	if !strings.Contains(profRec.Body.String(), `"Amina Updated"`) {
		t.Fatalf("expected updated name in response, got %s", profRec.Body.String())
	}

	unicode120 := strings.Repeat("é", 120)
	uniReq := httptest.NewRequest(http.MethodPatch, "/api/account/profile", strings.NewReader(`{"name":"`+unicode120+`"}`))
	uniReq.AddCookie(cookie)
	uniReq.Header.Set("X-CSRF-Token", csrf)
	uniRec := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(uniRec, uniReq)
	if uniRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/account/profile 120 runes: got %d want 200: %s", uniRec.Code, uniRec.Body.String())
	}

	unicode121 := strings.Repeat("é", 121)
	tooLongReq := httptest.NewRequest(http.MethodPatch, "/api/account/profile", strings.NewReader(`{"name":"`+unicode121+`"}`))
	tooLongReq.AddCookie(cookie)
	tooLongReq.Header.Set("X-CSRF-Token", csrf)
	tooLongRec := httptest.NewRecorder()
	api.server.Handler.ServeHTTP(tooLongRec, tooLongReq)
	if tooLongRec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH /api/account/profile 121 runes: got %d want 400: %s", tooLongRec.Code, tooLongRec.Body.String())
	}
}
