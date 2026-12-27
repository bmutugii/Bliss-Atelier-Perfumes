package web

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
)

func TestSEOPublicPages(t *testing.T) {
	store := &mockCatalog{products: []catalog.Product{
		{
			ID:           "p1",
			Slug:         "arabian-wood",
			Name:         "Arabian Wood",
			Category:     "Woody",
			CategorySlug: "woody",
			Description:  "Rich woody aroma",
			Notes:        "Sandalwood, Cedar",
			Size:         "100ml",
			PriceKes:     2500,
			Available:    true,
			Stock:        10,
			Images:       []string{"img/arabian%20wood.jpeg"},
		},
	}}

	h := Handler(store, SEOOptions{
		PublicSiteURL:   "https://example.com",
		IndexingEnabled: true,
	})

	for _, path := range []string{
		"/products/arabian-wood",
		"/categories/woody",
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("unexpected status: %d", rec.Code)
			}

			for _, expected := range []string{
				"Arabian Wood",
				`rel="canonical"`,
				"https://example.com" + path,
				"/img/arabian%20wood.jpeg",
			} {
				if !strings.Contains(rec.Body.String(), expected) {
					t.Errorf("missing %q", expected)
				}
			}

			if path == "/products/arabian-wood" {
				for _, expected := range []string{
					">Arabian Wood</h1>",
					">Rich woody aroma</p>",
					">Sandalwood, Cedar</p>",
					`<script type="application/ld+json">`,
				} {
					if !strings.Contains(rec.Body.String(), expected) {
						t.Errorf("missing rendered HTML: %s", expected)
					}
				}
			}
			if rec.Header().Get("X-Robots-Tag") != "" {
				t.Error("public page should be indexable")
			}
		})
	}
}

func TestSEOSitemap(t *testing.T) {
	store := &mockCatalog{products: []catalog.Product{
		{Slug: "arabian-wood", CategorySlug: "woody"},
		{Slug: "royal-night", CategorySlug: "woody"},
		{Slug: "invalid slug"},
	}}

	h := Handler(store, SEOOptions{
		PublicSiteURL:   "https://example.com",
		IndexingEnabled: true,
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rec.Code)
	}

	var doc sitemapDocument
	if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}

	expected := map[string]bool{
		"https://example.com/":                      true,
		"https://example.com/products/arabian-wood": true,
		"https://example.com/products/royal-night":  true,
		"https://example.com/categories/woody":      true,
	}

	for _, entry := range doc.URLs {
		if !expected[entry.Location] {
			t.Errorf("unexpected or duplicate URL: %s", entry.Location)
		}
		delete(expected, entry.Location)
		page := httptest.NewRecorder()
		path := strings.TrimPrefix(entry.Location, "https://example.com")
		h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, path, nil))
		if page.Code != http.StatusOK {
			t.Errorf("broken sitemap link %s: status %d", entry.Location, page.Code)
		}
	}

	if len(expected) != 0 {
		t.Errorf("missing URLs: %v", expected)
	}
}

func TestSEOStructuredData(t *testing.T) {
	seo := SEOOptions{
		PublicSiteURL:   "https://example.com",
		IndexingEnabled: true,
	}

	p := catalog.Product{
		Name:        "Arabian Wood",
		Slug:        "arabian-wood",
		Description: "Rich woody aroma",
		Category:    "Woody",
		PriceKes:    2500,
		Available:   true,
		Stock:       10,
		Images:      []string{"img/arabian%20wood.jpeg"},
	}

	var data map[string]any
	if err := json.Unmarshal([]byte(seo.productStructuredData(p)), &data); err != nil {
		t.Fatal(err)
	}

	if data["@type"] != "Product" || data["name"] != p.Name {
		t.Fatal("incorrect product schema")
	}

	offer, ok := data["offers"].(map[string]any)
	if !ok {
		t.Fatal("missing offer")
	}

	if offer["priceCurrency"] != "KES" ||
		offer["price"] != float64(2500) ||
		offer["availability"] != "https://schema.org/InStock" {
		t.Errorf("incorrect offer: %v", offer)
	}
}

func TestSEOIndexingProtection(t *testing.T) {
	store := &mockCatalog{}

	for _, enabled := range []bool{true, false} {
		h := Handler(store, SEOOptions{
			PublicSiteURL:   "https://example.com",
			IndexingEnabled: enabled,
		})

		paths := []string{
			"/admin",
			"/dashboard",
			"/cart",
			"/checkout",
			"/order/test-order",
		}

		if !enabled {
			paths = append(paths, "/")
		}

		for _, path := range paths {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

			if !strings.Contains(rec.Header().Get("X-Robots-Tag"), "noindex") {
				t.Errorf("missing noindex for %s (enabled=%t)", path, enabled)
			}
		}
	}
}

func TestSEOErrorResponses(t *testing.T) {
	seo := SEOOptions{
		PublicSiteURL:   "https://example.com",
		IndexingEnabled: true,
	}

	h := Handler(&mockCatalog{}, seo)

	for _, path := range []string{
		"/products/nonexistent",
		"/categories/nonexistent",
		"/products/INVALID",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: expected 404, got %d", path, rec.Code)
		}

		if !strings.Contains(rec.Header().Get("X-Robots-Tag"), "noindex") {
			t.Errorf("%s: missing noindex", path)
		}
	}

	h = Handler(nil, seo)

	for _, path := range []string{
		"/products/arabian-wood",
		"/categories/woody",
		"/sitemap.xml",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: expected 503, got %d", path, rec.Code)
		}
	}
}

func TestSEORobots(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		h := Handler(&mockCatalog{}, SEOOptions{
			PublicSiteURL:   "https://example.com",
			IndexingEnabled: enabled,
		})

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status: %d", rec.Code)
		}

		body := rec.Body.String()

		if enabled {
			if !strings.Contains(body, "Allow: /") ||
				!strings.Contains(body, "Sitemap: https://example.com/sitemap.xml") ||
				strings.Contains(body, "Disallow: /") {
				t.Errorf("incorrect production robots.txt: %s", body)
			}
		} else {
			if !strings.Contains(body, "Disallow: /") ||
				strings.Contains(body, "Sitemap:") {
				t.Errorf("incorrect staging robots.txt: %s", body)
			}
		}
	}
}

func TestSEOStagingProtection(t *testing.T) {
	store := &mockCatalog{products: []catalog.Product{
		{Slug: "arabian-wood", CategorySlug: "woody"},
	}}

	h := Handler(store, SEOOptions{})

	for _, path := range []string{
		"/products/arabian-wood",
		"/categories/woody",
		"/sitemap.xml",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if !strings.Contains(rec.Header().Get("X-Robots-Tag"), "noindex") {
			t.Errorf("missing noindex: %s", path)
		}

		expected := http.StatusOK
		if path == "/sitemap.xml" {
			expected = http.StatusNotFound
		}

		if rec.Code != expected {
			t.Errorf("%s: expected %d, got %d", path, expected, rec.Code)
		}
	}
}
