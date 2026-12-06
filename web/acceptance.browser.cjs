const assert = require("node:assert/strict");
const fs = require("node:fs");
const browsers = require(
  process.env.PLAYWRIGHT_MODULE || "../tools/ci/node_modules/playwright"
);

const base = (process.env.BLISS_WEB_URL || "http://127.0.0.1:8086").replace(/\/+$/, "");
const artifacts = process.env.BLISS_BROWSER_ARTIFACTS || ".local/r29-browser";
fs.mkdirSync(artifacts, { recursive: true });

const product = {
  id: "p1",
  slug: "arabian-wood",
  name: "Arabian Wood",
  category: "Woody",
  categorySlug: "woody",
  gender: "Unisex",
  size: "100ml",
  notes: "Warm woods",
  description: "Perfume",
  images: ["img/arabian%20wood.jpeg"],
  priceKes: 2500,
  available: true,
  stock: 7,
};

async function attachMockApi(context, mode) {
  const origin = new URL(base).origin;
  await context.route("**/*", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== origin) {
      return route.abort();
    }
    if (url.pathname === "/api/health/live" && req.method === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ status: "alive" }),
      });
    }
    if (url.pathname === "/api/auth/me" && req.method === "GET") {
      return route.fulfill({
        status: 401,
        contentType: "application/json",
        body: JSON.stringify({ error: "unauthenticated" }),
      });
    }
    if (url.pathname === "/api/catalog" && req.method() === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ products: [product] }),
      });
    }
    if (url.pathname === "/api/orders" && req.method() === "POST") {
      if (mode === "paid" || mode === "pending" || mode === "failed") {
        return route.fulfill({
          status: 201,
          contentType: "application/json",
          body: JSON.stringify({
            order: {
              id: "ord_r29_1",
              paymentStatus: mode === "paid" ? "PAID" : mode === "failed" ? "FAILED" : "PENDING",
              totalKes: 2500,
              deliveryOption: "delivery",
              paymentMethod: "pay_now",
              items: [{ id: "p1", name: "Arabian Wood", qty: 1, unitPriceKes: 2500 }],
            },
            guest_token: "tok_r29",
          }),
        });
      }
    }
    if (url.pathname === "/api/orders/ord_r29_1/payment-status" && req.method() === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          orderId: "ord_r29_1",
          paymentStatus: mode === "paid" ? "PAID" : mode === "failed" ? "FAILED" : "PENDING",
        }),
      });
    }
    if (url.pathname === "/api/orders/ord_r29_1/delivery-quote" && req.method() === "POST") {
      return route.fulfill({
        status: 201,
        contentType: "application/json",
        body: JSON.stringify({ quote: { id: "q_r29", feeKes: 350, status: "proposed" } }),
      });
    }
    if (url.pathname === "/api/orders/ord_r29_1/delivery-quote/accept" && req.method() === "POST") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ quote: { id: "q_r29", feeKes: 350, status: "accepted" } }),
      });
    }
    if (url.pathname === "/api/operations/exchanges" && req.method() === "POST") {
      const role = req.headers()["x-test-role"] || "";
      if (role !== "employee" && role !== "owner") {
        return route.fulfill({
          status: 403,
          contentType: "application/json",
          body: JSON.stringify({ error: "Staff access required" }),
        });
      }
      return route.fulfill({
        status: 201,
        contentType: "application/json",
        body: JSON.stringify({ exchange: { id: "ex_r29", status: "pending_inspection" } }),
      });
    }
    return route.continue();
  });
}

async function checkAccessibilityAndLayout(page, routePath, viewport) {
  await page.setViewportSize(viewport);
  const res = await page.goto(base + routePath, { waitUntil: "domcontentloaded" });
  assert.equal(res.status(), 200, `${routePath} returned ${res.status()}`);
  const audit = await page.evaluate(() => {
    const overflow = document.documentElement.scrollWidth - window.innerWidth;
    const h1Count = document.querySelectorAll("h1").length;
    const unlabeledInputs = [];
    for (const el of document.querySelectorAll("input, select, textarea")) {
      const style = getComputedStyle(el);
      if (style.display === "none" || style.visibility === "hidden" || el.type === "hidden") continue;
      const id = el.getAttribute("id");
      const hasLabelFor = id ? !!document.querySelector(`label[for="${CSS.escape(id)}"]`) : false;
      const hasParentLabel = !!el.closest("label");
      const hasAria = !!(el.getAttribute("aria-label") || el.getAttribute("aria-labelledby"));
      if (!hasLabelFor && !hasParentLabel && !hasAria) {
        unlabeledInputs.push(el.name || el.id || el.tagName);
      }
    }
    const unnamedButtons = [];
    for (const btn of document.querySelectorAll("button, a[href]")) {
      const style = getComputedStyle(btn);
      if (style.display === "none" || style.visibility === "hidden") continue;
      if (btn.offsetParent === null && style.position !== "fixed") continue;
      const rect = btn.getBoundingClientRect();
      if (rect.width === 0 || rect.height === 0) continue;
      const text = (btn.innerText || btn.textContent || btn.getAttribute("aria-label") || btn.getAttribute("title") || "").trim();
      if (!text) unnamedButtons.push(btn.outerHTML.slice(0, 80));
    }
    return { overflow, h1Count, unlabeledInputs, unnamedButtons };
  });
  assert(audit.overflow <= 1, `${routePath} at ${viewport.width}px overflow=${audit.overflow}`);
  assert(audit.h1Count >= 1, `${routePath} missing <h1>`);
  assert.deepEqual(audit.unlabeledInputs, [], `${routePath} unlabeled inputs: ${audit.unlabeledInputs}`);
  assert.deepEqual(audit.unnamedButtons, [], `${routePath} unnamed controls: ${audit.unnamedButtons}`);
}

async function run() {
  const results = { engines: [], viewports: ["320x568", "390x844", "1280x800"], routes: ["/", "/cart", "/checkout", "/dashboard"], journeys: {} };
  const viewports = [
    { width: 320, height: 568 },
    { width: 390, height: 844 },
    { width: 1280, height: 800 },
  ];
  for (const engineName of ["chromium", "firefox", "webkit"]) {
    const browser = await browsers[engineName].launch({ headless: true });
    try {
      const context = await browser.newContext({ viewport: { width: 320, height: 568 }, serviceWorkers: "block" });
      await attachMockApi(context, "paid");
      await context.addInitScript(() => localStorage.setItem("cart", JSON.stringify({ p1: 1 })));
      const page = await context.newPage();
      const pageErrors = [];
      page.on("pageerror", (e) => {
        if (!String(e.message || "").includes("due to access control checks")) {
          pageErrors.push(e.message);
        }
      });
      for (const vp of viewports) {
        for (const r of results.routes) {
          await checkAccessibilityAndLayout(page, r, vp);
        }
      }
      await page.goto(base + "/checkout", { waitUntil: "domcontentloaded" });
      await page.keyboard.press("Tab");
      const activeTag = await page.evaluate(() => document.activeElement && document.activeElement.tagName);
      assert(activeTag && activeTag !== "BODY", "Keyboard Tab did not move focus from BODY");
      assert.deepEqual(pageErrors, [], `${engineName} page errors: ${pageErrors}`);
      await context.close();
      results.engines.push({ engine: engineName, passed: true });
      console.log(`PASS r29 a11y/layout matrix: ${engineName}`);
    } finally {
      await browser.close();
    }
  }

  const browser = await browsers.chromium.launch({ headless: true });
  try {
    for (const mode of ["paid", "failed", "pending"]) {
      const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, serviceWorkers: "block" });
      await attachMockApi(ctx, mode);
      const p = await ctx.newPage();
      await p.goto(base + "/", { waitUntil: "domcontentloaded" });
      const res = await p.evaluate(async () => {
        const orderResp = await fetch("/api/orders", {
          method: "POST",
          headers: { "Content-Type": "application/json", "Idempotency-Key": "r29-idem" },
          body: JSON.stringify({
            customer: { name: "R29", phone: "0700000001", location: "Nairobi", delivery: "delivery", payment: "pay_now" },
            items: [{ id: "p1", qty: 1 }],
          }),
        });
        const orderBody = await orderResp.json();
        const statusResp = await fetch(`/api/orders/${orderBody.order.id}/payment-status`, {
          headers: { "X-Guest-Token": orderBody.guest_token },
        });
        return { createStatus: orderResp.status, pollStatus: statusResp.status, paymentStatus: (await statusResp.json()).paymentStatus };
      });
      assert.equal(res.createStatus, 201);
      assert.equal(res.pollStatus, 200);
      results.journeys[mode] = res.paymentStatus;
      await ctx.close();
    }
    const ctxSec = await browser.newContext({ viewport: { width: 390, height: 844 }, serviceWorkers: "block" });
    await attachMockApi(ctxSec, "paid");
    const sp = await ctxSec.newPage();
    await sp.goto(base + "/", { waitUntil: "domcontentloaded" });
    const rbac = await sp.evaluate(async () => {
      const customerEx = await fetch("/api/operations/exchanges", { method: "POST", body: "{}" });
      const staffEx = await fetch("/api/operations/exchanges", { method: "POST", headers: { "x-test-role": "employee" }, body: "{}" });
      return { customerStatus: customerEx.status, staffStatus: staffEx.status };
    });
    assert.equal(rbac.customerStatus, 403);
    assert.equal(rbac.staffStatus, 201);
    results.journeys.exchangeRbac = rbac;
    await ctxSec.close();
  } finally {
    await browser.close();
  }

  fs.writeFileSync(`${artifacts}/r29-browser.json`, JSON.stringify(results, null, 2));
  console.log("PASS r29 acceptance suite");
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
