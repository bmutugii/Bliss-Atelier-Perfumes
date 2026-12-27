package web

import (
	"encoding/json"
	"encoding/xml"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
	"regexp"
	"strings"
)

type SEOOptions struct {
	PublicSiteURL   string
	IndexingEnabled bool
}

type SEOMetadata struct {
	Description    string
	CanonicalURL   string
	StructuredData string
}

func (o SEOOptions) canonicalURL(path string) string {
	if o.PublicSiteURL == "" {
		return ""
	}
	return o.PublicSiteURL + path
}

func (o SEOOptions) productStructuredData(p catalog.Product) string {
	data := map[string]any{
		"@context":    "https://schema.org",
		"@type":       "Product",
		"name":        p.Name,
		"description": p.Description,
		"category":    p.Category,
	}

	if canonical := o.canonicalURL("/products/" + p.Slug); canonical != "" {
		data["url"] = canonical
	}
	if o.PublicSiteURL != "" {
		images := []string{}
		for _, img := range p.Images {
			if strings.HasPrefix(img, "img/") || strings.HasPrefix(img, "/img/") {
				images = append(images, o.canonicalURL("/"+strings.TrimLeft(img, "/")))
			}
		}
		if len(images) > 0 {
			data["image"] = images
		}
	}

	if p.PriceKes > 0 && (p.Available || p.Stock == 0) {
		availability := "https://schema.org/OutOfStock"
		if p.Available {
			availability = "https://schema.org/InStock"
		}
		data["offers"] = map[string]any{
			"@type":         "Offer",
			"priceCurrency": "KES",
			"price":         p.PriceKes,
			"availability":  availability,
		}
	}

	result, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	return string(result)
}

func productImagePath(img string) string {
	if strings.HasPrefix(img, "img/") {
		return "/" + img
	}
	return img
}

type sitemapEntry struct {
	Location string `xml:"loc"`
}

type sitemapDocument struct {
	XMLName xml.Name       `xml:"urlset"`
	XMLNS   string         `xml:"xmlns,attr"`
	URLs    []sitemapEntry `xml:"url"`
}

func (o SEOOptions) sitemap(products []catalog.Product) ([]byte, error) {
	doc := sitemapDocument{
		XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9",
	}

	seen := map[string]bool{}

	add := func(path string) {
		if !seen[path] {
			seen[path] = true
			doc.URLs = append(doc.URLs, sitemapEntry{
				Location: o.canonicalURL(path),
			})
		}
	}

	add("/")

	for _, p := range products {
		if validSlug(p.Slug) {
			add("/products/" + p.Slug)
		}
		if validSlug(p.CategorySlug) {
			add("/categories/" + p.CategorySlug)
		}
	}

	out, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), out...), nil
}

func (o SEOOptions) allowsIndexing(path string) bool {
	if !o.IndexingEnabled || o.PublicSiteURL == "" {
		return false
	}

	return path == "/" ||
		path == "/index.html" ||
		path == "/robots.txt" ||
		path == "/sitemap.xml" ||
		strings.HasPrefix(path, "/products/") ||
		strings.HasPrefix(path, "/categories/") ||
		strings.HasPrefix(path, "/img/") ||
		strings.HasPrefix(path, "/static/")
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func validSlug(slug string) bool {
	return slugPattern.MatchString(slug)
}
