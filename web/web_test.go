package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
)

type mockCatalog struct {
	products []catalog.Product
}

func (m *mockCatalog) Products(ctx context.Context) ([]catalog.Product, error) {
	return m.products, nil
}

func TestWebHandler_ScriptOrder(t *testing.T) {
	mockProducts := []catalog.Product{
		{
			ID:          "p1",
			Name:        "Arabian Wood",
			Category:    "Woody",
			Gender:      "Unisex",
			Size:        "100ml",
			Notes:       "Sandalwood, Cedar",
			Description: "Rich woody aroma",
			PriceKes:    2500,
			Available:   true,
			Images:      []string{"img/arabian%20wood.jpeg"},
		},
	}
	h := Handler(&mockCatalog{products: mockProducts})

	tests := []struct {
		name       string
		path       string
		pageScript string
		hasCatalog bool
	}{
		{"index collection", "/", "/static/app.js", true},
		{"dashboard page", "/dashboard", "/static/dashboard.js", true},
		{"admin entry", "/admin", "/static/dashboard.js", true},
		{"admin orders", "/admin/orders", "/static/dashboard.js", true},
		{"admin counter", "/admin/counter", "/static/dashboard.js", true},
		{"admin exchanges", "/admin/exchanges", "/static/dashboard.js", true},
		{"admin inventory", "/admin/inventory", "/static/dashboard.js", true},
		{"admin payments", "/admin/payments", "/static/dashboard.js", true},
		{"admin reports", "/admin/reports", "/static/dashboard.js", true},
		{"admin users", "/admin/users", "/static/dashboard.js", true},
		{"admin audit", "/admin/audit-logs", "/static/dashboard.js", true},
		{"cart page", "/cart", "/static/cart.js", true},
		{"checkout page", "/checkout", "/static/checkout.js", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected status 200, got %d", rec.Code)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("expected Cache-Control: no-store, got %q", cc)
			}
			body := rec.Body.String()

			sharedIdx := strings.Index(body, `<script src="/static/shared.js"></script>`)
			if sharedIdx == -1 {
				t.Fatalf("expected shared.js in response body")
			}

			pageScriptIdx := strings.Index(body, `<script src="`+tc.pageScript+`"></script>`)
			if pageScriptIdx == -1 {
				t.Fatalf("expected page script %s in response body", tc.pageScript)
			}

			if sharedIdx >= pageScriptIdx {
				t.Fatalf("script ordering violation: shared.js (idx %d) must appear before %s (idx %d)",
					sharedIdx, tc.pageScript, pageScriptIdx)
			}

			if tc.hasCatalog {
				catalogIdx := strings.Index(body, `<script id="catalogData" type="application/json">`)
				if catalogIdx == -1 {
					t.Fatalf("expected catalogData in response body")
				}
				if catalogIdx >= sharedIdx {
					t.Fatalf("script ordering violation: catalogData (idx %d) must appear before shared.js (idx %d)",
						catalogIdx, sharedIdx)
				}
			}
		})
	}
}

func TestWebHandler_CacheControl(t *testing.T) {
	mockProducts := []catalog.Product{
		{ID: "p1", Name: "Arabian Wood", PriceKes: 2500, Available: true},
	}
	h := Handler(&mockCatalog{products: mockProducts})

	routes := []string{
		"/",
		"/index.html",
		"/dashboard",
		"/dashboard.html",
		"/cart",
		"/cart.html",
		"/checkout",
		"/checkout.html",
	}

	for _, path := range routes {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+" "+path, func(t *testing.T) {
				req := httptest.NewRequest(method, path, nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("expected status 200, got %d", rec.Code)
				}
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Fatalf("expected Cache-Control: no-store on SSR page %s, got %q", path, cc)
				}
			})
		}
	}
}

func TestWebHandler_PWAAssets(t *testing.T) {
	h := Handler(&mockCatalog{})

	tests := []struct {
		path        string
		contentType string
	}{
		{"/manifest.json", "application/manifest+json"},
		{"/sw.js", "application/javascript"},
		{"/offline.html", "text/html"},
		{"/static/icons/icon-192.png", "image/png"},
		{"/static/icons/icon-512.png", "image/png"},
		{"/static/pwa.js", "javascript"},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected status 200, got %d", rec.Code)
			}

			if !strings.Contains(rec.Header().Get("Content-Type"), tc.contentType) {
				t.Fatalf("unexpected content type: %s",
					rec.Header().Get("Content-Type"))
			}

			if rec.Body.Len() == 0 {
				t.Fatal("expected non-empty response")
			}
		})
	}
}

func TestWebHandler_PWAMetadata(t *testing.T) {
	h := Handler(&mockCatalog{})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()

	expected := []string{
		`rel="manifest"`,
		`href="/manifest.json"`,
		`name="theme-color"`,
		`rel="apple-touch-icon"`,
		`src="/static/pwa.js"`,
		`id="pwaInstallButton"`,
		`id="pwaIOSBanner"`,
		`id="pwaIOSDismiss"`,
	}

	for _, value := range expected {
		if !strings.Contains(body, value) {
			t.Errorf("missing PWA element: %s", value)
		}
	}
}

func TestWebHandler_PrivacyNoticeRendered(t *testing.T) {
	h := Handler(&mockCatalog{})
	for _, path := range []string{"/", "/cart", "/checkout"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{`id="privacyNoticeTrigger"`, `id="privacyModal"`, `Privacy &amp; Data Notice`, `session-only`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: expected %q in rendered HTML", path, want)
			}
		}
	}
}

func TestWebHandler_WishlistRoute(t *testing.T) {
	h := Handler(&mockCatalog{})
	for _, path := range []string{"/wishlist", "/wishlist.html"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			`/static/wishlist.js`,
			`data-wishlist-count`,
			`id="wishlistGrid"`,
			`id="wishlistEmpty"`,
			`id="clearWishlistBtn"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: expected %q in rendered HTML", path, want)
			}
		}
	}
}

func TestWebHandler_DashboardLinksHiddenByDefault(t *testing.T) {
	h := Handler(&mockCatalog{})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/dashboard" data-staff-only hidden`) {
		t.Fatalf("expected nav dashboard link to be hidden with data-staff-only")
	}
	if !strings.Contains(body, `class="account-dashboard" href="/dashboard" data-staff-only hidden`) {
		t.Fatalf("expected account dropdown dashboard link to be hidden with data-staff-only")
	}
	if !strings.Contains(body, `id="googleSignInPrompt"`) {
		t.Fatalf("expected dismissible googleSignInPrompt in layout")
	}
}

func TestWebHandler_OrderConfirmationAndTrackingRoutes(t *testing.T) {
	h := Handler(&mockCatalog{})
	cases := []struct {
		path   string
		script string
		marker string
	}{
		{"/order/ord_123/confirmation", "/static/order-confirmation.js", `id="confirmationContent"`},
		{"/order-confirmation", "/static/order-confirmation.js", `id="confirmationContent"`},
		{"/order/ord_123/track", "/static/order-tracking.js", `id="trackingTimeline"`},
		{"/track-order", "/static/order-tracking.js", `id="trackingTimeline"`},
		{"/orders/track", "/static/order-tracking.js", `id="trackingTimeline"`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s: expected Cache-Control no-store, got %q", tc.path, got)
		}
		body := rec.Body.String()
		if !strings.Contains(body, tc.script) {
			t.Fatalf("%s: expected script %q", tc.path, tc.script)
		}
		if !strings.Contains(body, tc.marker) {
			t.Fatalf("%s: expected marker %q", tc.path, tc.marker)
		}
	}
}

func TestWebHandler_AccountRoute(t *testing.T) {
	h := Handler(&mockCatalog{})
	for _, path := range []string{"/account", "/account.html"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			`/static/account.js`,
			`href="/account"`,
			`id="panel-profile"`,
			`id="panel-orders"`,
			`id="panel-addresses"`,
			`id="panel-preferences"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: expected %q in rendered HTML", path, want)
			}
		}
	}
}
