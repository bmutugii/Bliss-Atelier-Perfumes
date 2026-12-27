// Package web renders Templ pages and serves static assets.
package web

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/a-h/templ"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/httpapi"
)

//go:embed static/*
var staticFS embed.FS

// Handler returns an HTTP handler that serves Templ-rendered pages and static assets.
func Handler(catalogStore httpapi.Catalog, options ...SEOOptions) http.Handler {
	mux := http.NewServeMux()
	var seo SEOOptions
	if len(options) > 0 {
		seo = options[0]
	}
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if !seo.IndexingEnabled || seo.PublicSiteURL == "" {
			w.Write([]byte("User-agent: *\nDisallow: /\n"))
			return
		}
		w.Write([]byte("User-agent: *\nAllow: /\nSitemap: " + seo.canonicalURL("/sitemap.xml") + "\n"))
	})
	mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		if !seo.IndexingEnabled || seo.PublicSiteURL == "" {
			http.NotFound(w, r)
			return
		}
		if catalogStore == nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		products, err := catalogStore.Products(r.Context())
		if err != nil {
			http.Error(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		data, err := seo.sitemap(products)
		if err != nil {
			http.Error(w, "Sitemap unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Write(data)
	})

	fetchProducts := func(r *http.Request) []catalog.Product {
		if catalogStore == nil {
			return nil
		}
		products, err := catalogStore.Products(r.Context())
		if err != nil {
			return nil
		}
		return products
	}

	render := func(w http.ResponseWriter, r *http.Request, title string, pageScript string, page templ.Component) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		products := fetchProducts(r)
		metadata := SEOMetadata{}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			metadata = SEOMetadata{
				Description:  "Explore the fragrance collection at Bliss Atelier Perfumes.",
				CanonicalURL: seo.canonicalURL("/"),
			}
		}
		if err := LayoutSEO(title, pageScript, products, metadata, page).Render(r.Context(), w); err != nil {
			http.Error(w, "render error", http.StatusInternalServerError)
		}
	}
	noindexError := func(w http.ResponseWriter, msg string, code int) {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		http.Error(w, msg, code)
	}
	mux.HandleFunc("GET /categories/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if !validSlug(r.PathValue("slug")) {
			w.Header().Set("X-Robots-Tag", "noindex")
			http.NotFound(w, r)
			return
		}
		if catalogStore == nil {
			noindexError(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		products, err := catalogStore.Products(r.Context())
		if err != nil {
			noindexError(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		var matches []catalog.Product
		for _, p := range products {
			if p.CategorySlug == r.PathValue("slug") {
				matches = append(matches, p)
			}
		}
		if len(matches) == 0 {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := LayoutSEO(matches[0].Category, "", products, SEOMetadata{Description: "Explore " + matches[0].Category + " fragrances at Bliss Atelier Perfumes.", CanonicalURL: seo.canonicalURL("/categories/" + matches[0].CategorySlug)}, CategoryPage(matches[0].Category, matches)).Render(r.Context(), w); err != nil {
			noindexError(w, "render error", http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /products/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if !validSlug(r.PathValue("slug")) {
			w.Header().Set("X-Robots-Tag", "noindex")
			http.NotFound(w, r)
			return
		}
		if catalogStore == nil {
			noindexError(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		products, err := catalogStore.Products(r.Context())
		if err != nil {
			noindexError(w, "Catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		for _, p := range products {
			if p.Slug == r.PathValue("slug") {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				if err := LayoutSEO(p.Name, "", products, SEOMetadata{StructuredData: seo.productStructuredData(p), Description: p.Description, CanonicalURL: seo.canonicalURL("/products/" + p.Slug)}, ProductPage(p)).Render(r.Context(), w); err != nil {
					noindexError(w, "render error", http.StatusInternalServerError)
				}
				return
			}
		}
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		http.NotFound(w, r)
	})

	// Serve static assets
	staticSub, err := fs.Sub(staticFS, "static")
	if err == nil {
		fileServer := http.FileServer(http.FS(staticSub))
		staticPrefixHandler := http.StripPrefix("/static/", fileServer)

		mux.Handle("GET /static/", staticPrefixHandler)
		mux.Handle("HEAD /static/", staticPrefixHandler)

		// Serve images requested at /img/
		mux.Handle("GET /img/", fileServer)
		mux.Handle("HEAD /img/", fileServer)

		// Legacy direct root static assets
		for _, name := range []string{"checkout.js", "shared.js", "style.css", "tailwind.css", "app.js", "cart.js", "dashboard.js"} {
			mux.Handle("GET /"+name, fileServer)
			mux.Handle("HEAD /"+name, fileServer)
		}

		// Progressive Web App assets
		pwaAssets := map[string]string{
			"manifest.json": "application/manifest+json",
			"offline.html":  "text/html; charset=utf-8",
			"sw.js":         "application/javascript; charset=utf-8",
		}
		for name, contentType := range pwaAssets {
			mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", contentType)
				w.Header().Set("Cache-Control", "no-cache")
				fileServer.ServeHTTP(w, r)
			})
		}
	}

	// Pages (both canonical paths and legacy .html aliases)
	for _, method := range []string{"GET", "HEAD"} {
		mux.HandleFunc(method+" /order/{id}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			render(w, r, "Your order", "/static/checkout.js", CheckoutPage())
		})
		mux.HandleFunc(method+" /order/{id}/confirmation", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			render(w, r, "Order Confirmation", "/static/order-confirmation.js", OrderConfirmationPage())
		})
		mux.HandleFunc(method+" /order-confirmation", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			render(w, r, "Order Confirmation", "/static/order-confirmation.js", OrderConfirmationPage())
		})
		mux.HandleFunc(method+" /order/{id}/track", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			render(w, r, "Track Order", "/static/order-tracking.js", OrderTrackingPage())
		})
		mux.HandleFunc(method+" /track-order", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			render(w, r, "Track Order", "/static/order-tracking.js", OrderTrackingPage())
		})
		mux.HandleFunc(method+" /orders/track", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			render(w, r, "Track Order", "/static/order-tracking.js", OrderTrackingPage())
		})
	}
	for _, path := range []string{"/admin", "/admin/orders", "/admin/counter", "/admin/exchanges", "/admin/inventory", "/admin/payments", "/admin/reports", "/admin/users", "/admin/audit-logs"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			render(w, r, "Dashboard", "/static/dashboard.js", DashboardPage(nil))
		})
		mux.HandleFunc("HEAD "+path, func(w http.ResponseWriter, r *http.Request) {
			render(w, r, "Dashboard", "/static/dashboard.js", DashboardPage(nil))
		})
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Collection", "/static/app.js", IndexPage(fetchProducts(r)))
	})
	mux.HandleFunc("HEAD /{$}", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Collection", "/static/app.js", IndexPage(fetchProducts(r)))
	})
	mux.HandleFunc("GET /index.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Collection", "/static/app.js", IndexPage(fetchProducts(r)))
	})
	mux.HandleFunc("HEAD /index.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Collection", "/static/app.js", IndexPage(fetchProducts(r)))
	})

	mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Dashboard", "/static/dashboard.js", DashboardPage(fetchProducts(r)))
	})
	mux.HandleFunc("HEAD /dashboard", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Dashboard", "/static/dashboard.js", DashboardPage(fetchProducts(r)))
	})
	mux.HandleFunc("GET /dashboard.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Dashboard", "/static/dashboard.js", DashboardPage(fetchProducts(r)))
	})
	mux.HandleFunc("HEAD /dashboard.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Dashboard", "/static/dashboard.js", DashboardPage(fetchProducts(r)))
	})

	mux.HandleFunc("GET /cart", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Cart", "/static/cart.js", CartPage())
	})
	mux.HandleFunc("HEAD /cart", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Cart", "/static/cart.js", CartPage())
	})
	mux.HandleFunc("GET /cart.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Cart", "/static/cart.js", CartPage())
	})
	mux.HandleFunc("HEAD /cart.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Cart", "/static/cart.js", CartPage())
	})

	mux.HandleFunc("GET /wishlist", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Wishlist", "/static/wishlist.js", WishlistPage())
	})
	mux.HandleFunc("HEAD /wishlist", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Wishlist", "/static/wishlist.js", WishlistPage())
	})
	mux.HandleFunc("GET /wishlist.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Wishlist", "/static/wishlist.js", WishlistPage())
	})
	mux.HandleFunc("HEAD /wishlist.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Wishlist", "/static/wishlist.js", WishlistPage())
	})

	mux.HandleFunc("GET /account", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "My Account", "/static/account.js", AccountPage())
	})
	mux.HandleFunc("HEAD /account", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "My Account", "/static/account.js", AccountPage())
	})
	mux.HandleFunc("GET /account.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "My Account", "/static/account.js", AccountPage())
	})
	mux.HandleFunc("HEAD /account.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "My Account", "/static/account.js", AccountPage())
	})

	mux.HandleFunc("GET /checkout", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Checkout", "/static/checkout.js", CheckoutPage())
	})
	mux.HandleFunc("HEAD /checkout", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Checkout", "/static/checkout.js", CheckoutPage())
	})
	mux.HandleFunc("GET /checkout.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Checkout", "/static/checkout.js", CheckoutPage())
	})
	mux.HandleFunc("HEAD /checkout.html", func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "Checkout", "/static/checkout.js", CheckoutPage())
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !seo.allowsIndexing(r.URL.Path) {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// Ensure templ is used
var _ templ.Component
