# R24 - Crawlable product pages and SEO

Issue: #30
Backlog: BAP-016
Status: Implementation completed; acceptance pending.

## Implementation

- Server-rendered product and category pages.
- Stable slug-based URLs.
- Canonical URLs and metadata.
- Product JSON-LD with catalog-derived pricing and availability.
- Dynamic XML sitemap and robots.txt.
- Indexing disabled by default.
- Private-route noindex headers.
- Optimized image layout dimensions.

## Local verification

- Go regression tests: passed.
- Go vet: passed.
- JavaScript tests: 3 passed.
- Tailwind build: passed.
- SEO unit tests: passed.
- Chromium mobile browser test: passed with JavaScript disabled.
- Product navigation and image loading: passed.
- Rendered JSON-LD validation: passed.
- Local HTTP and sitemap verification: passed.
- Git diff validation: passed.

## PR #122 review fixes

- SEO environment variables forwarded in both Compose files.
- Caddy noindex headers added to API and health routes.
- Both Compose configurations validated successfully.
- Explicit SEO settings and disabled defaults verified.
- Go tests, Go vet and JavaScript regression tests passed.
- Caddy validation and runtime header tests pending: local Docker engine unavailable.

## Configuration and compatibility

- GO_PUBLIC_SITE_URL
- GO_SEO_INDEXING_ENABLED
- Database migration: N/A.
- Existing API contracts: unchanged.
- Rollback: disable indexing and redeploy frontend.

## Security and operations

- SEO configuration contains no credentials.
- Structured data uses public catalog information.
- Existing authentication requirements remain unchanged.
- Monitor catalog failures, HTTP 503 responses and broken links.
- Robots directives do not replace access controls.

## Outstanding acceptance requirements

- Business approval of contact information.
- Approved delivery, exchange and privacy policies.
- Product and image rights confirmation.
- Correct social media links.
- External schema validation and cross-browser verification.
- Production domain confirmation.
- Search Console verification under R32.
- PR and CI evidence.

Production indexing must remain disabled until approval.
