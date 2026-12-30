const assert = require("node:assert/strict");
const fs = require("node:fs");
const browsers = require(
  process.env.PLAYWRIGHT_MODULE || "../tools/ci/node_modules/playwright",
);

const base = (process.env.BLISS_WEB_URL || "http://127.0.0.1:8086").replace(
  /\/+$/,
  "",
);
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
  let retryCalled = false;
  let statusPollsAfterRetry = 0;
  let quoteAccepted = false;
  await context.route("**/*", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== origin) {
      return route.fulfill({ status: 200, contentType: "text/css", body: "" });
    }
    if (url.pathname === "/api/health/live" && req.method() === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ status: "alive" }),
      });
    }
    if (url.pathname === "/api/auth/me" && req.method() === "GET") {
      return route.fulfill({
        status: 401,
        contentType: "application/json",
        body: JSON.stringify({ error: "unauthenticated" }),
      });
    }
    if (url.pathname === "/api/events/funnel" && req.method() === "POST") {
      return route.fulfill({
        status: 202,
        contentType: "application/json",
        body: JSON.stringify({ status: "accepted" }),
      });
    }
    if (url.pathname === "/api/catalog" && req.method() === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ products: [product] }),
      });
    }
    const hold = new Date(Date.now() + 900000).toISOString();
    const attempt = {
      id: "att-1",
      attemptNumber: 1,
      status:
        mode === "paid"
          ? "succeeded"
          : mode === "failed"
            ? "failed"
            : "accepted",
      errorMessage:
        mode === "failed" ? "User cancelled transaction" : undefined,
      amountKes: 2500,
      phone: "254712345678",
      createdAt: new Date().toISOString(),
    };
    const isQuote = mode === "quote";
    const order = {
      id: "ord_r29_1",
      payment_status: "PENDING",
      delivery_option: isQuote ? "delivery" : "pickup",
      total_kes: 2500,
      hold_expires_at: hold,
      items: [
        { product_name: "Arabian Wood", quantity: 1, subtotal_kes: 2500 },
      ],
      payable_breakdown: isQuote ? undefined : { payable_merchant_kes: 2500 },
    };
    if (url.pathname === "/api/orders" && req.method() === "POST") {
      if (
        mode === "paid" ||
        mode === "pending" ||
        mode === "failed" ||
        isQuote
      ) {
        return route.fulfill({
          status: 201,
          contentType: "application/json",
          body: JSON.stringify({
            order: {
              ...order,
              deliveryOption: isQuote ? "delivery" : "pickup",
              reservation: { expiresAt: hold },
            },
            guest_token: "tok_r29",
            quote_required: isQuote,
          }),
        });
      }
    }
    if (
      url.pathname === "/api/orders/ord_r29_1/delivery-quote" &&
      req.method() === "GET"
    ) {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          quote: {
            version: 1,
            amount_kes: 350,
            fee_recipient: "merchant",
            arrangement: "Bodaboda to Nyali",
            status: quoteAccepted ? "accepted" : "pending",
            expires_at: hold,
          },
          breakdown: quoteAccepted
            ? { payable_merchant_kes: 2850, customer_direct_kes: 0 }
            : undefined,
        }),
      });
    }
    if (
      url.pathname === "/api/orders/ord_r29_1/delivery-quote/accept" &&
      req.method() === "POST"
    ) {
      quoteAccepted = true;
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          quote: {
            version: 1,
            amount_kes: 350,
            fee_recipient: "merchant",
            arrangement: "Bodaboda to Nyali",
            status: "accepted",
            expires_at: hold,
          },
        }),
      });
    }
    if (
      url.pathname === "/api/orders/ord_r29_1/retry-payment" &&
      req.method() === "POST"
    ) {
      retryCalled = true;
      statusPollsAfterRetry = 0;
      return route.fulfill({
        status: 201,
        contentType: "application/json",
        body: JSON.stringify({
          attempt: { ...attempt, status: "accepted", errorMessage: undefined },
        }),
      });
    }
    if (
      url.pathname === "/api/orders/ord_r29_1/payment-status" &&
      req.method() === "GET"
    ) {
      if (retryCalled) {
        statusPollsAfterRetry += 1;
      }
      const settled = retryCalled && statusPollsAfterRetry >= 2;
      const currentStatus = settled
        ? mode === "paid"
          ? "PAID"
          : mode === "failed"
            ? "FAILED"
            : "PENDING"
        : "PENDING";
      const currentAttempt = !retryCalled
        ? null
        : settled
          ? attempt
          : { ...attempt, status: "accepted", errorMessage: undefined };
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          orderId: "ord_r29_1",
          paymentStatus: currentStatus,
          latestAttempt: currentAttempt,
          receiptNumber: settled && mode === "paid" ? "QWE123RTY" : "",
          expiresAt: hold,
          isExpired: false,
        }),
      });
    }
    if (
      url.pathname === "/api/orders/ord_r29_1/attempts" &&
      req.method() === "GET"
    ) {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ attempts: [attempt] }),
      });
    }
    if (url.pathname === "/api/orders/ord_r29_1" && req.method() === "GET") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({ order }),
      });
    }
    return route.continue();
  });
}

async function checkAccessibilityAndLayout(page, routePath, viewport) {
  await page.setViewportSize(viewport);
  const res = await page.goto(base + routePath, {
    waitUntil: "domcontentloaded",
  });
  assert.equal(res.status(), 200, `${routePath} returned ${res.status()}`);
  const audit = await page.evaluate(() => {
    const overflow = document.documentElement.scrollWidth - window.innerWidth;
    const h1Count = document.querySelectorAll("h1").length;
    const unlabeledInputs = [];
    for (const el of document.querySelectorAll("input, select, textarea")) {
      const style = getComputedStyle(el);
      if (
        style.display === "none" ||
        style.visibility === "hidden" ||
        el.type === "hidden"
      )
        continue;
      const id = el.getAttribute("id");
      const hasLabelFor = id
        ? !!document.querySelector(`label[for="${CSS.escape(id)}"]`)
        : false;
      const hasParentLabel = !!el.closest("label");
      const hasAria = !!(
        el.getAttribute("aria-label") || el.getAttribute("aria-labelledby")
      );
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
      const text = (
        btn.innerText ||
        btn.textContent ||
        btn.getAttribute("aria-label") ||
        btn.getAttribute("title") ||
        ""
      ).trim();
      if (!text) unnamedButtons.push(btn.outerHTML.slice(0, 80));
    }
    return { overflow, h1Count, unlabeledInputs, unnamedButtons };
  });
  assert(
    audit.overflow <= 1,
    `${routePath} at ${viewport.width}px overflow=${audit.overflow}`,
  );
  assert(audit.h1Count >= 1, `${routePath} missing <h1>`);
  assert.deepEqual(
    audit.unlabeledInputs,
    [],
    `${routePath} unlabeled inputs: ${audit.unlabeledInputs}`,
  );
  assert.deepEqual(
    audit.unnamedButtons,
    [],
    `${routePath} unnamed controls: ${audit.unnamedButtons}`,
  );
}

async function run() {
  const results = {
    engines: [],
    viewports: ["320x568", "390x844", "1280x800"],
    routes: ["/", "/cart", "/checkout", "/dashboard"],
    journeys: {},
  };
  const viewports = [
    { width: 320, height: 568 },
    { width: 390, height: 844 },
    { width: 1280, height: 800 },
  ];
  for (const engineName of ["chromium", "firefox", "webkit"]) {
    const browser = await browsers[engineName].launch({ headless: true });
    try {
      const context = await browser.newContext({
        viewport: { width: 320, height: 568 },
        serviceWorkers: "block",
      });
      await attachMockApi(context, "paid");
      await context.addInitScript(() =>
        localStorage.setItem("cart", JSON.stringify({ p1: 1 })),
      );
      const page = await context.newPage();
      const pageErrors = [];
      const consoleErrors = [];
      const serverErrors = [];
      page.on("pageerror", (e) => {
        if (!String(e.message || "").includes("due to access control checks")) {
          pageErrors.push(e.message);
        }
      });
      page.on("console", (msg) => {
        if (msg.type() === "error") {
          const text = msg.text();
          if (
            !text.includes("401") &&
            !text.includes("due to access control checks")
          ) {
            consoleErrors.push(text);
          }
        }
      });
      page.on("response", (res) => {
        if (res.status() >= 500) {
          serverErrors.push(`${res.status()} ${res.url()}`);
        }
      });
      for (const vp of viewports) {
        for (const r of results.routes) {
          await checkAccessibilityAndLayout(page, r, vp);
        }
      }
      await page.goto(base + "/checkout", { waitUntil: "domcontentloaded" });
      await page.keyboard.press("Tab");
      const activeTag = await page.evaluate(
        () => document.activeElement && document.activeElement.tagName,
      );
      assert(
        activeTag && activeTag !== "BODY",
        "Keyboard Tab did not move focus from BODY",
      );
      assert.deepEqual(
        pageErrors,
        [],
        `${engineName} page errors: ${pageErrors}`,
      );
      assert.deepEqual(
        consoleErrors,
        [],
        `${engineName} console errors: ${consoleErrors}`,
      );
      assert.deepEqual(
        serverErrors,
        [],
        `${engineName} 5xx responses: ${serverErrors}`,
      );
      await context.close();
      results.engines.push({ engine: engineName, passed: true });
      console.log(`PASS r29 a11y/layout matrix: ${engineName}`);
    } finally {
      await browser.close();
    }
  }

  const browser = await browsers.chromium.launch({ headless: true });
  try {
    for (const mode of ["paid", "failed", "pending", "quote"]) {
      const ctx = await browser.newContext({
        viewport: { width: 390, height: 844 },
        serviceWorkers: "block",
      });
      await ctx.addInitScript(() => {
        if (!localStorage.getItem("cart")) {
          localStorage.setItem("cart", JSON.stringify({ p1: 1 }));
        }
      });
      await attachMockApi(ctx, mode);
      const p = await ctx.newPage();
      await p.goto(base + "/checkout", { waitUntil: "domcontentloaded" });
      await p.locator("#checkoutTotal").filter({ hasText: "2500" }).waitFor();
      await p.fill("#customerName", "Test Shopper");
      await p.fill("#customerPhone", "0712345678");
      if (mode === "quote") {
        await p.check("input[name=delivery][value=delivery]");
        await p.fill("#customerLocation", "Nyali Links Road");
        await p.click("#placeOrder");
        await p.waitForURL("**/order/ord_r29_1");
        await p.waitForSelector("#acceptQuote:visible");
        await p.click("#acceptQuote");
        await p.waitForSelector("#payOrder:visible");
        assert.match(await p.textContent("#payableTotal"), /2,850/);
        results.journeys.quote = "ACCEPTED";
      } else {
        await p.check("input[name=delivery][value=pickup]");
        await p.click("#placeOrder");
        await p.waitForURL("**/order/ord_r29_1");
        await p.waitForSelector("#payOrder:visible");
        await p.click("#payOrder");
        await p.waitForFunction(() =>
          document
            .getElementById("paymentTitle")
            .textContent.includes("Check your phone"),
        );
        await p.click("#refreshOrder");
        if (mode === "paid") {
          await p.waitForFunction(
            () =>
              document.getElementById("paymentTitle").textContent ===
              "Payment confirmed",
          );
          assert.match(await p.textContent("#paymentReceipt"), /QWE123RTY/);
        } else if (mode === "failed") {
          await p.waitForSelector("#payOrder:visible");
          assert.match(
            await p.textContent("#paymentMessage"),
            /User cancelled/,
          );
        } else {
          await p.waitForFunction(() =>
            document
              .getElementById("paymentTitle")
              .textContent.includes("Check your phone"),
          );
        }
        results.journeys[mode] = mode.toUpperCase();
      }
      await ctx.close();
    }
  } finally {
    await browser.close();
  }

  fs.writeFileSync(
    `${artifacts}/r29-browser.json`,
    JSON.stringify(results, null, 2),
  );
  console.log("PASS r29 acceptance suite");
}

run().catch((err) => {
  console.error(err);
  process.exit(1);
});
