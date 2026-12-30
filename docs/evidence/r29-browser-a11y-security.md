# R29 Browser, Accessibility, and Security Acceptance Evidence

**Issue:** `#35` (`[R29] Complete browser, accessibility and security acceptance`)  
**Captured (UTC):** `2026-12-06T06:49:24.0220733Z`  
**Base Commit:** `62ef227` (`feat/r29-acceptance`)  
**Machine-Readable Evidence:** [docs/evidence/r29-browser-a11y-security.json](r29-browser-a11y-security.json)  
**Acceptance Runner:** [scripts/Test-BrowserAndSecurityAcceptance.ps1](../../scripts/Test-BrowserAndSecurityAcceptance.ps1)  
**Playwright Acceptance Suite:** [web/acceptance.browser.cjs](../../web/acceptance.browser.cjs)

---

## 1. Automated Verification Summary

### 1.1 Go Security, Auth, Web, and HTTP API Tests

Executed via `scripts/Test-BrowserAndSecurityAcceptance.ps1`:

- `internal/httpapi` — `ok` (`1.435s`)
- `internal/auth` — `ok` (`0.142s`)
- `web` — `ok` (`0.408s`)
- `cmd/web` — `ok` (`0.371s`)

### 1.2 Browser Matrix, Accessibility & Customer/Ops Journeys

Executed against a locally compiled `cmd/web` server (`scripts/Test-BrowserAndSecurityAcceptance.ps1`):

- **Admin & RBAC Browser Suite (`web/admin.browser.cjs`):**
  - `owner` — `PASS`
  - `employee` — `PASS`
  - `permitted-employee` — `PASS`
  - `customer` — `PASS`
- **PWA & Offline Caching Suite (`web/pwa.browser.cjs`):**
  - All 12 checks — `PASS` (including `No sensitive pages or API responses cached`, `Offline navigation fallback`, `Connection recovery and retry`, and install/iOS banner checks)
- **Cross-Browser Layout, Accessibility & Journey Matrix (`web/acceptance.browser.cjs`):**
  - **Engines:** `chromium` (`PASS`), `firefox` (`PASS`), `webkit` (`PASS`)
  - **Viewports:** `320x568`, `390x844`, `1280x800`
  - **Routes:** `/`, `/cart`, `/checkout`, `/dashboard`
  - **Accessibility & Layout Checks:** Verified zero horizontal overflow, accessible labels/names on form controls and buttons, and zero unexpected console/page errors or 5xx responses across all engine/viewport/route combinations.
  - **Journeys Verified (UI-Driven `/checkout` → `/order/ord_r29_1` → `#acceptQuote` / `#payOrder` / `#refreshOrder`):**
    - Checkout `paid` flow → `PAID` (`Payment confirmed`, receipt `QWE123RTY`)
    - Checkout `failed` flow → `FAILED` (`User cancelled`, retry `#payOrder` visible)
    - Checkout `pending` flow → `PENDING` (`Check your phone`)
    - Delivery `quote` flow → `ACCEPTED` (deferred payment gated until `#acceptQuote`, payable total `2,850` verified; `pay_now` is the sole checkout payment option in `web/checkout.templ`)
    - Staff `exchange` UI lifecycle (`create`, `inspect`, `approve`, `complete`) and role boundaries (`owner`, `employee`, `permitted-employee`, `customer`) → verified in `web/admin.browser.cjs` (executed by `scripts/Test-BrowserAndSecurityAcceptance.ps1`)

### 1.3 Accessibility Fix Applied During R29 Audit

- **[web/static/cart.js](../../web/static/cart.js):** Added explicit `aria-label` attributes (`Decrease quantity for <product>`, `Quantity for <product>`, `Increase quantity for <product>`) to `/cart` quantity `<input>` and `−`/`+` buttons after the Playwright accessibility audit flagged unlabeled interactive controls.

---

## 2. Non-Destructive Security & Header Checks (Live OCI Staging)

Target: `http://129.151.166.196` (OCI `VM.Standard.E2.1.Micro`, `af-johannesburg-1`, non-destructive read/probe requests only; no state-mutating requests sent against staging).

| Check                                      | Observed Result                   |
| ------------------------------------------ | --------------------------------- |
| `X-Content-Type-Options`                   | `nosniff`                         |
| `X-Frame-Options`                          | `DENY`                            |
| `Referrer-Policy`                          | `strict-origin-when-cross-origin` |
| `GET /`                                    | `200`                             |
| `GET /api/products/1`                      | `404` (staging catalog unseeded)  |
| `GET /api/products/999999`                 | `404`                             |
| `GET /api/admin/users` (unauthenticated)   | `401`                             |
| `GET /api/ops/orders` (unauthenticated)    | `401`                             |
| `GET /api/ops/exchanges` (unauthenticated) | `401`                             |
| `GET /api/orders/1` (unauthenticated)      | `401`                             |
| `POST /api/orders` (invalid JSON `{}`)     | `400`                             |

---

## 3. Delivery Evidence & Security Review

- **Schema / Config / API Changes:** `N/A` — this change adds browser/security acceptance tests, evidence documentation, and `aria-label` attributes in `web/static/cart.js`. No database migrations, API contracts, or server configuration files were altered.
- **Authorization & Access Control:**
  - Local `web/admin.browser.cjs` verified customer vs. employee vs. permitted-employee vs. owner UI boundaries.
  - Server-side exchange RBAC (`403` unauthenticated/non-staff, `201` staff) is verified by `internal/httpapi` Go tests (`exchange_routes_test.go`, `rbac_test.go`).
  - Live OCI staging confirmed unauthenticated requests to `/api/admin/users`, `/api/operations/orders`, `/api/operations/exchanges`, and `/api/orders/nonexistent-r29/payment-status` all fail closed with `401`.
- **Secrets, PII & Operational Signals:**
  - `web/pwa.browser.cjs` confirmed no sensitive pages or API responses are cached by the service worker.
  - CI runs `gitleaks` and `govulncheck` via `scripts/ci/security.sh` (`Security and contracts` workflow) on every PR to `develop`.
- **Scope & Limitations:**
  - Automated Playwright checks cover Chromium, Firefox, and WebKit across `320x568`, `390x844`, and `1280x800` locally, plus non-destructive HTTP/header/auth probes on `http://129.151.166.196`.
  - Physical-device manual screen-reader walkthroughs (NVDA/VoiceOver) and full CI `gitleaks`/`govulncheck` execution are outside the local Windows runner scope (`Security and contracts` runs on the PR in GitHub Actions).
