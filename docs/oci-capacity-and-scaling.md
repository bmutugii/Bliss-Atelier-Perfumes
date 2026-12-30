# OCI Always Free Capacity Findings & Zero-Cost Scaling Plan

**Live Staging VM:** `bliss-atelier-vm` (`VM.Standard.E2.1.Micro`, `129.151.166.196`, `af-johannesburg-1`)  
**Related Issues:** #124, #126, #36

---

## 1. OCI Capacity Check Results (`af-johannesburg-1`)

`oci compute compute-capacity-report create` in `KcKr:AF-JOHANNESBURG-1-AD-1` (2026-12-04) reported `OUT_OF_HOST_CAPACITY` for all additional Always Free compute shapes:

| Shape                             | Config              | Status                 |
| :-------------------------------- | :------------------ | :--------------------- |
| `VM.Standard.A1.Flex`             | 4 OCPU / 24 GB RAM  | `OUT_OF_HOST_CAPACITY` |
| `VM.Standard.A1.Flex`             | 2 OCPU / 12 GB RAM  | `OUT_OF_HOST_CAPACITY` |
| `VM.Standard.A1.Flex`             | 1 OCPU / 6 GB RAM   | `OUT_OF_HOST_CAPACITY` |
| `VM.Standard.E2.1.Micro` (2nd VM) | 1/8 OCPU / 1 GB RAM | `OUT_OF_HOST_CAPACITY` |

---

## 2. Measured `E2.1.Micro` Limits & Resource-Cap Policy

- **Observed Baseline:** A 30-second `10 req/s` read-only probe against `http://129.151.166.196/` completed `118` requests (`2.67 req/s` achieved, `183` dropped, `p95 = 15.54s`, `66.10%` timeout rate). `E2.1.Micro` is suitable for staging and low-volume early launch (**<2.5 req/s** uncached origin traffic).
- **Keep Container Caps Enabled:** Do **not** remove `mem_limit` / `cpus` on `E2.1.Micro` (`952 MiB` RAM), as uncapped containers risk host-level swap thrashing or kernel OOM-killing `sshd`/`dockerd`. Keep total container caps under `~750 MiB` on `E2.1.Micro` (`db: 384m`, `api: 128m`, `frontend: 128m`, `redis: 64m–96m`) and raise them (`db: 2g–4g`, `api: 512m–1g`, `frontend: 512m`, `redis: 256m`) after upgrading to `A1.Flex`.

---

## 3. Zero-Cost Scaling Plan ($0/month)

1. **Cloudflare Edge in Front of OCI (#124, #126):** Once a domain is pointed to `129.151.166.196`, enable Cloudflare DNS Proxy + CDN + WAF in front of Caddy. Enabling Cloudflare Proxy alone only caches static extensions (not HTML or JSON, especially where origin sends `Cache-Control: no-store`), so configure explicit Cloudflare Cache Rules for verified public storefront responses (`/img/*`, `/static/*`, and explicitly verified public catalog/storefront responses) while excluding personalized, authenticated, and transactional routes (`/api/auth/*`, `/api/orders/*`, `/api/admin/*`, `/api/operations/*`, and requests with session cookies such as `bliss_session`). Validate `CF-Cache-Status` (`HIT` vs. `BYPASS`/`DYNAMIC`) and measure the resulting origin offload rate after enabling rules, update `GO_TRUSTED_PROXIES`, and verify NCBA IPN callbacks pass through WAF rules.
2. **Claim `VM.Standard.A1.Flex` When Capacity Opens (#126):** Periodically re-check `af-johannesburg-1` capacity (often opens during off-peak UTC hours) and migrate the stack to `2–4 OCPU / 12–24 GB RAM`.
3. **Fix `bliss_catalog` SSR Permission (#126):** Grant `bliss_catalog` `SELECT` on `stock_reservation_item` / `stock_reservation` (or adjust the catalog query) to eliminate `permission denied` errors logged on `frontend` SSR requests.
4. **Re-verify R30 (#36):** Re-run the R30 steady/burst/2-hour soak suite on the upgraded `A1.Flex` host to confirm `<300ms` read p95, `<700ms` write p95, and `<0.5%` 5xx.
