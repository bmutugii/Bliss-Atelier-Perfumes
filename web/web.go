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
func Handler(catalogStore httpapi.Catalog) http.Handler {
	mux := http.NewServeMux()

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
		if err := Layout(title, pageScript, products, page).Render(r.Context(), w); err != nil {
			http.Error(w, "render error", http.StatusInternalServerError)
		}
	}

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
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// Ensure templ is used
var _ templ.Component
