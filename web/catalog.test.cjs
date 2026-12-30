const { test } = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");

function createMockDOM(catalogData = null) {
  const listeners = {};
  const elements = {};

  function makeEl(id = "") {
    const el = {
      id,
      innerHTML: "",
      textContent: "",
      value: id.toLowerCase().includes("select") ? "all" : "",
      disabled: false,
      dataset: {},
      children: [],
      style: {},
      classList: {
        add: () => {},
        remove: () => {},
        toggle: () => {},
        contains: () => false,
      },
      addEventListener: (e, cb) => {
        el._listeners = el._listeners || {};
        el._listeners[e] = el._listeners[e] || [];
        el._listeners[e].push(cb);
      },
      appendChild: (child) => {
        el.children.push(child);
        return child;
      },
      querySelectorAll: (sel) => {
        if (sel.includes("product-thumb-btn")) return [];
        return [];
      },
      querySelector: () => null,
      setAttribute: (k, v) => {
        el[k] = v;
      },
      getAttribute: (k) => el[k] || null,
    };
    return el;
  }

  return {
    addEventListener: (e, cb) => {
      listeners[e] = listeners[e] || [];
      listeners[e].push(cb);
    },
    dispatchEvent: (e) => {
      (listeners[e.type] || []).forEach((cb) => cb(e));
    },
    querySelector: (sel) => {
      if (sel === 'meta[name="api-base-url"]') {
        return { content: "" };
      }
      return null;
    },
    querySelectorAll: () => [],
    getElementById: (id) => {
      if (id === "catalogData" && catalogData) {
        return { textContent: JSON.stringify(catalogData) };
      }
      if (!elements[id]) {
        elements[id] = makeEl(id);
      }
      return elements[id];
    },
    createElement: (tag) => makeEl(tag),
    body: makeEl("body"),
  };
}

test("database prices load, failures preserve products while gating purchases, stale carts block", async () => {
  let response;
  const context = vm.createContext({
    document: createMockDOM(),
    window: {
      location: { href: "" },
      addEventListener: () => {},
      scrollTo: () => {},
      scrollY: 0,
    },
    localStorage: { getItem: () => null, setItem: () => {} },
    setTimeout: () => {},
    setInterval: () => {},
    AbortSignal,
    URLSearchParams,
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    Date,
    fetch: async () => response,
  });
  vm.runInContext(
    fs.readFileSync(__dirname + "/static/shared.js", "utf8"),
    context,
  );
  const product = {
    id: "p1",
    name: "A <perfume>",
    category: "Woody",
    gender: "Unisex",
    size: "100ml",
    notes: "",
    description: "",
    priceKes: 2500,
    available: true,
    images: ["img/arabian%20wood.jpeg"],
  };

  // 1. Initial failure with no prior catalog results in unavailable empty catalog
  response = { ok: false };
  await vm.runInContext("loadCatalog()", context);
  assert.equal(vm.runInContext("PRODUCTS.length", context), 0);
  assert.equal(vm.runInContext("catalogState", context), "unavailable");
  assert.equal(vm.runInContext("catalogFresh()", context), false);

  // 2. Successful fetch transitions to ready and loads products
  response = { ok: true, json: async () => ({ products: [product] }) };
  await vm.runInContext("loadCatalog()", context);
  assert.equal(vm.runInContext('getProduct("p1").priceKes', context), 2500);
  assert.equal(
    vm.runInContext('getProduct("p1").name', context),
    "A <perfume>",
  );
  assert.equal(vm.runInContext("catalogState", context), "ready");
  assert.equal(vm.runInContext("catalogFresh()", context), true);

  vm.runInContext("cart = {p1: 2}", context);
  assert.equal(vm.runInContext("cartTotal()", context), 5000);
  assert.equal(vm.runInContext("cartAvailable()", context), true);

  // 3. Stale cache age blocks purchasing
  vm.runInContext("catalogLoadedAt = Date.now() - 61000", context);
  assert.equal(vm.runInContext("cartAvailable()", context), false);
  assert.equal(vm.runInContext("catalogFresh()", context), false);

  // 4. API refresh failure preserves existing products for browsing but marks catalog stale and gates purchases
  response = { ok: false };
  await vm.runInContext("loadCatalog()", context);
  assert.equal(vm.runInContext("PRODUCTS.length", context), 1);
  assert.equal(vm.runInContext("catalogState", context), "stale");
  assert.equal(vm.runInContext("catalogFresh()", context), false);
  assert.equal(vm.runInContext("cartAvailable()", context), false);

  // Attempting to add to cart during stale catalog is gated
  vm.runInContext("addToCart('p1')", context);
  assert.equal(vm.runInContext("cart.p1", context), 2);

  // 5. Unsafe media response is rejected; existing valid catalog is preserved and kept stale
  response = {
    ok: true,
    json: async () => ({
      products: [{ ...product, images: ["javascript:alert(1)"] }],
    }),
  };
  await vm.runInContext("loadCatalog()", context);
  assert.equal(vm.runInContext("PRODUCTS.length", context), 1);
  assert.equal(vm.runInContext("catalogState", context), "stale");
  assert.equal(vm.runInContext("catalogFresh()", context), false);
});

test("SSR products preserved during API refresh failure while gating purchases and allowing browsing", async () => {
  const sharedCode = fs.readFileSync(__dirname + "/static/shared.js", "utf8");
  const appCode = fs.readFileSync(__dirname + "/static/app.js", "utf8");

  const sampleCatalog = [
    {
      id: "p1",
      name: "Arabian Wood",
      category: "Woody",
      gender: "Unisex",
      size: "100ml",
      notes: "Sandalwood, Cedar",
      description: "Warm woody scent",
      priceKes: 2500,
      available: true,
      images: ["img/arabian%20wood.jpeg"],
    },
  ];

  const dom = createMockDOM(sampleCatalog);
  let response = { ok: false };
  const context = vm.createContext({
    document: dom,
    window: {
      location: { href: "" },
      addEventListener: () => {},
      scrollTo: () => {},
      scrollY: 0,
    },
    localStorage: {
      getItem: () => "{}",
      setItem: () => {},
    },
    setTimeout: () => {},
    setInterval: () => {},
    AbortSignal,
    URLSearchParams,
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    Date,
    fetch: async () => response,
    console,
  });

  // Load shared.js which parses SSR embedded catalogData
  vm.runInContext(sharedCode, context);
  assert.equal(vm.runInContext("PRODUCTS.length", context), 1);
  assert.equal(vm.runInContext("catalogState", context), "ready");

  // Load app.js
  vm.runInContext(appCode, context);

  // Background API refresh fails (e.g. backend API unavailable during SSR fallback)
  response = { ok: false };
  await vm.runInContext("loadCatalog()", context);

  // SSR products must remain preserved in memory for browsing
  assert.equal(
    vm.runInContext("PRODUCTS.length", context),
    1,
    "PRODUCTS must remain preserved when API refresh fails",
  );
  assert.equal(
    vm.runInContext("catalogState", context),
    "stale",
    "catalogState must be stale on refresh failure",
  );
  assert.equal(
    vm.runInContext("catalogFresh()", context),
    false,
    "catalogFresh() must be false when catalogState is stale",
  );
  assert.equal(
    vm.runInContext("cartAvailable()", context),
    false,
    "cartAvailable() must gate purchases when stale",
  );

  // Product cards remain rendered in productGrid; NOT replaced with "Collection unavailable"
  const gridEl = dom.getElementById("productGrid");
  assert.doesNotMatch(
    gridEl.textContent,
    /Collection unavailable/,
    "productGrid must not be replaced with unavailable message when SSR products exist",
  );
  assert.match(
    gridEl.innerHTML,
    /Arabian Wood/,
    "productGrid must keep rendered products visible for browsing",
  );
  assert.match(
    gridEl.innerHTML,
    /Prices unavailable/,
    "product card button must indicate prices unavailable and gate purchasing",
  );

  // Product modal opens for browsing details even when stale, with purchase gated
  vm.runInContext("openProductModal('p1')", context);
  const modalName = dom.getElementById("modalName");
  const modalAdd = dom.getElementById("modalAddToCart");
  assert.equal(modalName.textContent, "Arabian Wood");
  assert.equal(
    modalAdd.disabled,
    true,
    "modal add to cart button must be disabled when catalog is stale",
  );
  assert.equal(
    modalAdd.textContent,
    "Prices unavailable",
    "modal add to cart button must show Prices unavailable",
  );

  // Calling addToCart directly during stale catalog must be a no-op
  vm.runInContext("addToCart('p1')", context);
  assert.equal(
    vm.runInContext("cart.p1", context),
    undefined,
    "cart must not accept items while catalog is stale",
  );
});

test("page scripts (app.js, cart.js, checkout.js) execute cleanly after shared.js, fail if loaded before", () => {
  const sharedCode = fs.readFileSync(__dirname + "/static/shared.js", "utf8");
  const appCode = fs.readFileSync(__dirname + "/static/app.js", "utf8");
  const cartCode = fs.readFileSync(__dirname + "/static/cart.js", "utf8");
  const checkoutCode = fs.readFileSync(
    __dirname + "/static/checkout.js",
    "utf8",
  );
  const dashboardCode = fs.readFileSync(
    __dirname + "/static/dashboard.js",
    "utf8",
  );

  const sampleCatalog = [
    {
      id: "p1",
      name: "Arabian Wood",
      category: "Woody",
      gender: "Unisex",
      size: "100ml",
      notes: "Sandalwood, Cedar",
      description: "Warm woody scent",
      priceKes: 2500,
      available: true,
      images: ["img/arabian%20wood.jpeg"],
    },
  ];

  function makeContext(withCatalog = true) {
    return vm.createContext({
      document: createMockDOM(withCatalog ? sampleCatalog : null),
      window: {
        location: { href: "" },
        addEventListener: () => {},
        scrollTo: () => {},
        scrollY: 0,
      },
      localStorage: {
        getItem: () => JSON.stringify({ p1: 1 }),
        setItem: () => {},
      },
      setTimeout: () => {},
      setInterval: () => {},
      AbortSignal,
      Event: class {
        constructor(t) {
          this.type = t;
        }
      },
      Date,
      fetch: async () => ({ ok: true, json: async () => ({ products: [] }) }),
      console,
    });
  }

  // 1. Without shared.js first, page scripts must fail with ReferenceError
  const bareContext1 = makeContext();
  assert.throws(
    () => vm.runInContext(appCode, bareContext1),
    /ReferenceError/,
    "app.js must throw ReferenceError if shared.js is missing",
  );

  const bareContext2 = makeContext();
  assert.throws(
    () => vm.runInContext(cartCode, bareContext2),
    /ReferenceError/,
    "cart.js must throw ReferenceError if shared.js is missing",
  );

  const bareContext3 = makeContext();
  assert.doesNotThrow(
    () => vm.runInContext(checkoutCode, bareContext3),
    "checkout.js should defer when the shopper context is unavailable",
  );

  const bareContext4 = makeContext();
  assert.throws(
    () => vm.runInContext(dashboardCode, bareContext4),
    /ReferenceError/,
    "dashboard.js must throw ReferenceError if shared.js is missing",
  );

  // 2. With shared.js loaded first, each page script must initialize cleanly
  const ctxIndex = makeContext(true);
  vm.runInContext(sharedCode, ctxIndex);
  assert.doesNotThrow(
    () => vm.runInContext(appCode, ctxIndex),
    "app.js should run cleanly after shared.js",
  );

  const ctxCart = makeContext(true);
  vm.runInContext(sharedCode, ctxCart);
  assert.doesNotThrow(
    () => vm.runInContext(cartCode, ctxCart),
    "cart.js should run cleanly after shared.js",
  );

  const ctxCheckout = makeContext(true);
  vm.runInContext(sharedCode, ctxCheckout);
  assert.doesNotThrow(
    () => vm.runInContext(checkoutCode, ctxCheckout),
    "checkout.js should run cleanly after shared.js",
  );

  const ctxDashboard = makeContext(true);
  vm.runInContext(sharedCode, ctxDashboard);
  assert.doesNotThrow(
    () => vm.runInContext(dashboardCode, ctxDashboard),
    "dashboard.js should run cleanly after shared.js",
  );
});

test("wishlist persistence, toggle, and moveToCart honor catalog freshness", () => {
  const sharedCode = fs.readFileSync(__dirname + "/static/shared.js", "utf8");
  const wishlistCode = fs.readFileSync(
    __dirname + "/static/wishlist.js",
    "utf8",
  );
  const storage = {};
  const sampleCatalog = [
    {
      id: "p1",
      name: "Arabian Wood",
      slug: "arabian-wood",
      category: "Woody",
      gender: "Unisex",
      notes: "Sandalwood, Cedar",
      priceKes: 2500,
      available: true,
      images: ["img/arabian%20wood.jpeg"],
    },
    {
      id: "p2",
      name: "Velvet Oud",
      slug: "velvet-oud",
      category: "Oriental",
      gender: "Unisex",
      notes: "Oud, Rose",
      priceKes: 2500,
      available: false,
      images: ["img/velvet%20oud.jpeg"],
    },
  ];

  function makeWishlistContext(withCatalog) {
    const doc = createMockDOM(withCatalog ? sampleCatalog : null);
    const origGetById = doc.getElementById.bind(doc);
    doc.getElementById = (id) => {
      if (id === "cart-toast") return null;
      return origGetById(id);
    };
    const origCreateElement = doc.createElement.bind(doc);
    doc.createElement = (tag) => {
      const el = origCreateElement(tag);
      el.querySelector = () => ({ textContent: "" });
      el.classList = { add: () => {}, remove: () => {} };
      return el;
    };
    if (!doc.body) {
      doc.body = { appendChild: () => {} };
    } else if (!doc.body.appendChild) {
      doc.body.appendChild = () => {};
    }
    return vm.createContext({
      document: doc,
      window: {
        location: { href: "" },
        addEventListener: () => {},
        dispatchEvent: () => {},
      },
      localStorage: {
        getItem: (k) => (k in storage ? storage[k] : null),
        setItem: (k, v) => {
          storage[k] = String(v);
        },
        removeItem: (k) => {
          delete storage[k];
        },
      },
      setTimeout: () => {},
      setInterval: () => {},
      AbortSignal,
      CustomEvent: class {
        constructor(t, init) {
          this.type = t;
          this.detail = init && init.detail;
        }
      },
      Event: class {
        constructor(t) {
          this.type = t;
        }
      },
      Date,
      fetch: async () => ({
        ok: true,
        json: async () => ({ products: sampleCatalog }),
      }),
      console,
    });
  }

  const ctx = makeWishlistContext(true);
  vm.runInContext(sharedCode, ctx);
  assert.doesNotThrow(() => vm.runInContext(wishlistCode, ctx));

  assert.strictEqual(vm.runInContext('toggleWishlist("p1")', ctx), true);
  assert.strictEqual(vm.runInContext('isWishlisted("p1")', ctx), true);
  assert.strictEqual(vm.runInContext("wishlistCount()", ctx), 1);

  assert.strictEqual(vm.runInContext('toggleWishlist("p2")', ctx), true);
  assert.strictEqual(vm.runInContext("wishlistCount()", ctx), 2);
  assert.strictEqual(vm.runInContext('moveToCart("p2")', ctx), false);
  assert.strictEqual(vm.runInContext('isWishlisted("p2")', ctx), true);

  assert.strictEqual(vm.runInContext('moveToCart("p1")', ctx), true);
  assert.strictEqual(vm.runInContext('isWishlisted("p1")', ctx), false);
  assert.strictEqual(vm.runInContext("cart.p1", ctx), 1);

  vm.runInContext('PRODUCTS[0].stock = 1; toggleWishlist("p1")', ctx);
  assert.strictEqual(vm.runInContext('moveToCart("p1")', ctx), false);
  assert.strictEqual(vm.runInContext('isWishlisted("p1")', ctx), true);
  assert.strictEqual(vm.runInContext("cart.p1", ctx), 1);

  vm.runInContext("clearWishlist()", ctx);
  assert.strictEqual(vm.runInContext("wishlistCount()", ctx), 0);

  const staleCtx = makeWishlistContext(false);
  vm.runInContext(sharedCode, staleCtx);
  vm.runInContext(wishlistCode, staleCtx);
  vm.runInContext('toggleWishlist("p1")', staleCtx);
  assert.strictEqual(vm.runInContext('moveToCart("p1")', staleCtx), false);
});

test("out-of-stock products can be added to cart and trigger restock notifications when available", () => {
  const sharedCode = fs.readFileSync(__dirname + "/static/shared.js", "utf8");
  const storage = {};
  const dispatched = [];
  const sentNotifications = [];
  const doc = createMockDOM([
    {
      id: "p2",
      name: "Velvet Oud",
      category: "Oriental",
      gender: "Unisex",
      size: "30 ml",
      notes: "Oud, Rose",
      description: "Rich oud",
      priceKes: 2500,
      available: false,
      stock: 0,
      images: ["img/velvet%20oud.jpeg"],
    },
  ]);
  const origGetById = doc.getElementById.bind(doc);
  doc.getElementById = (id) => (id === "cart-toast" ? null : origGetById(id));
  const origCreateElement = doc.createElement.bind(doc);
  doc.createElement = (tag) => {
    const el = origCreateElement(tag);
    el.querySelector = () => ({ textContent: "" });
    el.classList = { add: () => {}, remove: () => {} };
    return el;
  };
  doc.body = { appendChild: () => {} };
  doc.dispatchEvent = (evt) => {
    dispatched.push(evt);
  };

  class MockNotification {
    constructor(title, opts) {
      sentNotifications.push({ title, opts });
    }
  }
  MockNotification.permission = "granted";

  const ctx = vm.createContext({
    document: doc,
    window: {
      location: { href: "" },
      addEventListener: () => {},
      dispatchEvent: () => {},
    },
    localStorage: {
      getItem: (k) => (k in storage ? storage[k] : null),
      setItem: (k, v) => {
        storage[k] = String(v);
      },
      removeItem: (k) => {
        delete storage[k];
      },
    },
    Notification: MockNotification,
    setTimeout: () => {},
    setInterval: () => {},
    AbortSignal,
    CustomEvent: class {
      constructor(t, init) {
        this.type = t;
        this.detail = init && init.detail;
      }
    },
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    Date,
    fetch: async () => ({ ok: true, json: async () => ({ products: [] }) }),
    console,
  });

  vm.runInContext(sharedCode, ctx);
  vm.runInContext('addToCart("p2")', ctx);
  assert.strictEqual(vm.runInContext("cart.p2", ctx), 1);
  assert.strictEqual(vm.runInContext("cartAvailable()", ctx), false);
  assert.deepStrictEqual(JSON.parse(storage.bliss_restock_watch || "[]"), [
    "p2",
  ]);

  vm.runInContext("PRODUCTS[0].available = true; PRODUCTS[0].stock = 5;", ctx);
  const notified = vm.runInContext("notifyRestockedProducts()", ctx);
  assert.strictEqual(notified.length, 1);
  assert.strictEqual(vm.runInContext("cartAvailable()", ctx), true);
  assert.deepStrictEqual(JSON.parse(storage.bliss_restock_watch || "[]"), []);
  assert.strictEqual(sentNotifications.length, 1);
  assert.ok(dispatched.some((e) => e.type === "restockAvailable"));
});

test("account.js manages scoped delivery addresses and preferences cleanly", () => {
  const accountCode = fs.readFileSync(__dirname + "/static/account.js", "utf8");
  const storage = {};
  const ctx = vm.createContext({
    document: {
      addEventListener: () => {},
      querySelectorAll: () => [],
      getElementById: () => null,
    },
    window: {
      addEventListener: () => {},
    },
    localStorage: {
      getItem: (k) => (k in storage ? storage[k] : null),
      setItem: (k, v) => {
        storage[k] = String(v);
      },
      removeItem: (k) => {
        delete storage[k];
      },
    },
    console,
  });

  assert.doesNotThrow(() => vm.runInContext(accountCode, ctx));

  assert.strictEqual(
    vm.runInContext("getAccountStorageScope(null)", ctx),
    "guest",
  );
  assert.strictEqual(
    vm.runInContext('getAccountStorageScope({ id: "usr_1" })', ctx),
    "usr_1",
  );

  vm.runInContext(
    'saveAddress({ id: "a1", label: "Home", recipient: "Amina", phone: "0712345678", area: "Nyali" }, "usr_1")',
    ctx,
  );
  vm.runInContext(
    'saveAddress({ id: "a2", label: "Office", recipient: "Amina", phone: "0712345678", area: "CBD", isDefault: true }, "usr_1")',
    ctx,
  );
  const addrs = vm.runInContext('loadSavedAddresses("usr_1")', ctx);
  assert.strictEqual(addrs.length, 2);
  assert.strictEqual(addrs[0].id, "a2");
  assert.strictEqual(addrs[0].isDefault, true);
  assert.strictEqual(addrs[1].isDefault, false);

  vm.runInContext('setDefaultAddress("a1", "usr_1")', ctx);
  const afterDefault = vm.runInContext('loadSavedAddresses("usr_1")', ctx);
  assert.strictEqual(afterDefault.find((a) => a.id === "a1").isDefault, true);
  assert.strictEqual(afterDefault.find((a) => a.id === "a2").isDefault, false);

  vm.runInContext('deleteAddress("a1", "usr_1")', ctx);
  const afterDelete = vm.runInContext('loadSavedAddresses("usr_1")', ctx);
  assert.strictEqual(afterDelete.length, 1);
  assert.strictEqual(afterDelete[0].id, "a2");
  assert.strictEqual(afterDelete[0].isDefault, true);

  vm.runInContext(
    'saveAccountPreferences({ notes: ["Woody", "Oriental"], deliveryOption: "pickup" }, "usr_1")',
    ctx,
  );
  const prefs = vm.runInContext('loadAccountPreferences("usr_1")', ctx);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(prefs)), {
    notes: ["Woody", "Oriental"],
    deliveryOption: "pickup",
  });

  const brokenStorageCtx = vm.createContext({
    document: {
      addEventListener: () => {},
      querySelectorAll: () => [],
      getElementById: () => null,
    },
    window: { addEventListener: () => {} },
    localStorage: {
      getItem: () => null,
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    },
    console,
  });
  vm.runInContext(accountCode, brokenStorageCtx);
  assert.throws(
    () =>
      vm.runInContext(
        'saveAddress({ label: "Home", recipient: "Amina", phone: "0712345678", area: "Nyali" }, "usr_1")',
        brokenStorageCtx,
      ),
    /Browser storage is unavailable/,
  );
  assert.throws(
    () =>
      vm.runInContext(
        'saveAccountPreferences({ notes: ["Woody"], deliveryOption: "delivery" }, "usr_1")',
        brokenStorageCtx,
      ),
    /Browser storage is unavailable/,
  );
});

test("order confirmation, tracking timeline, and 3-day dismissible sign-in prompt behave accurately", () => {
  const confirmCode = fs.readFileSync(
    __dirname + "/static/order-confirmation.js",
    "utf8",
  );
  const trackCode = fs.readFileSync(
    __dirname + "/static/order-tracking.js",
    "utf8",
  );
  const shopperCode = fs.readFileSync(__dirname + "/static/shopper.js", "utf8");

  const confirmCtx = vm.createContext({
    document: { addEventListener: () => {} },
    window: { addEventListener: () => {} },
    URLSearchParams,
    console,
  });
  vm.runInContext(confirmCode, confirmCtx);
  assert.strictEqual(
    vm.runInContext(
      'resolveOrderIdFromLocation("/order/ord_42/confirmation", "", null)',
      confirmCtx,
    ),
    "ord_42",
  );
  assert.strictEqual(
    vm.runInContext(
      'resolveOrderIdFromLocation("/order-confirmation", "?id=ord_99", { id: "ord_1" })',
      confirmCtx,
    ),
    "ord_99",
  );
  assert.strictEqual(
    vm.runInContext(
      'extractOrderReceipt({}, { receiptNumber: "QWE12345" })',
      confirmCtx,
    ),
    "QWE12345",
  );
  assert.strictEqual(
    vm.runInContext(
      'extractOrderReceipt({ latest_attempt: { providerReferenceId: "REF99" } }, {})',
      confirmCtx,
    ),
    "REF99",
  );
  const confirmTotals = vm.runInContext(
    "computeConfirmationTotals({ total_kes: 2500, delivery_quote: { amount_kes: 350 }, payable_breakdown: { items_subtotal_kes: 2500, transport_fee_kes: 350, payable_merchant_kes: 2850, customer_direct_kes: 0 } })",
    confirmCtx,
  );
  assert.deepStrictEqual(JSON.parse(JSON.stringify(confirmTotals)), {
    itemsSubtotal: 2500,
    deliveryFee: 350,
    grandTotal: 2850,
  });
  const courierTotals = vm.runInContext(
    "computeConfirmationTotals({ total_kes: 2500, delivery_quote: { amount_kes: 400 }, payable_breakdown: { items_subtotal_kes: 2500, transport_fee_kes: 400, payable_merchant_kes: 2500, customer_direct_kes: 400 } })",
    confirmCtx,
  );
  assert.deepStrictEqual(JSON.parse(JSON.stringify(courierTotals)), {
    itemsSubtotal: 2500,
    deliveryFee: 400,
    grandTotal: 2900,
  });

  const trackCtx = vm.createContext({
    document: { addEventListener: () => {} },
    window: { addEventListener: () => {} },
    URLSearchParams,
    console,
  });
  vm.runInContext(trackCode, trackCtx);
  const pickupPaidSteps = vm.runInContext(
    'buildOrderTimeline({ delivery_option: "pickup", payment_status: "PAID", fulfillment_status: "fulfilled", created_at: "2026-12-20T10:00:00Z" }, { paymentStatus: "PAID" })',
    trackCtx,
  );
  assert.strictEqual(pickupPaidSteps.length, 4);
  assert.deepStrictEqual(
    Array.from(pickupPaidSteps, (s) => s.state),
    ["done", "done", "done", "done"],
  );

  const deliveryPendingSteps = vm.runInContext(
    'buildOrderTimeline({ delivery_option: "delivery", payment_status: "PENDING", fulfillment_status: "unfulfilled", delivery_quote: { status: "pending", amount_kes: 350 } }, { paymentStatus: "PENDING" })',
    trackCtx,
  );
  assert.deepStrictEqual(
    Array.from(deliveryPendingSteps, (s) => s.state),
    ["done", "active", "pending", "pending"],
  );
  assert.ok(deliveryPendingSteps[1].note.includes("KES 350"));
  assert.strictEqual(
    vm.runInContext(
      "computeTrackingTotal({ total_kes: 2500, delivery_quote: { amount_kes: 350 }, payable_breakdown: { items_subtotal_kes: 2500, transport_fee_kes: 350, payable_merchant_kes: 2850, customer_direct_kes: 0 } })",
      trackCtx,
    ),
    2850,
  );
  assert.strictEqual(
    vm.runInContext(
      "computeTrackingTotal({ total_kes: 2500, delivery_quote: { amount_kes: 400 }, payable_breakdown: { items_subtotal_kes: 2500, transport_fee_kes: 400, payable_merchant_kes: 2500, customer_direct_kes: 400 } })",
      trackCtx,
    ),
    2900,
  );

  const storage = {};
  const promptEl = { hidden: true };
  const linkEl = { href: "" };
  const shopperCtx = vm.createContext({
    location: { pathname: "/", search: "" },
    document: {
      addEventListener: () => {},
      querySelectorAll: () => [],
      getElementById: (id) => {
        if (id === "googleSignInPrompt") return promptEl;
        if (id === "googleSignInPromptLink") return linkEl;
        return null;
      },
    },
    window: {
      BlissConnection: { offline: false, dropped: () => {} },
      addEventListener: () => {},
      dispatchEvent: () => {},
    },
    localStorage: {
      getItem: (k) => (k in storage ? storage[k] : null),
      setItem: (k, v) => {
        storage[k] = String(v);
      },
      removeItem: (k) => {
        delete storage[k];
      },
    },
    AbortSignal,
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    fetch: async () => ({
      ok: false,
      status: 401,
      headers: { get: () => "" },
      json: async () => ({ error: "unauthenticated" }),
    }),
    crypto: { randomUUID: () => "uuid-1" },
    Date,
    console,
  });
  vm.runInContext(shopperCode, shopperCtx);
  const now = 1_700_000_000_000;
  assert.strictEqual(
    vm.runInContext(
      `window.BlissShopper.shouldShowSignInPrompt(null, "/", ${now})`,
      shopperCtx,
    ),
    true,
  );
  assert.strictEqual(
    vm.runInContext(
      `window.BlissShopper.shouldShowSignInPrompt({ id: "usr_1" }, "/", ${now})`,
      shopperCtx,
    ),
    false,
  );
  assert.strictEqual(
    vm.runInContext(
      `window.BlissShopper.shouldShowSignInPrompt(null, "/dashboard", ${now})`,
      shopperCtx,
    ),
    false,
  );
  vm.runInContext(
    `window.BlissShopper.dismissSignInPrompt(${now})`,
    shopperCtx,
  );
  assert.strictEqual(
    vm.runInContext(
      `window.BlissShopper.shouldShowSignInPrompt(null, "/", ${now + 2 * 24 * 60 * 60 * 1000})`,
      shopperCtx,
    ),
    false,
  );
  assert.strictEqual(
    vm.runInContext(
      `window.BlissShopper.shouldShowSignInPrompt(null, "/", ${now + 3 * 24 * 60 * 60 * 1000 + 1000})`,
      shopperCtx,
    ),
    true,
  );
});

test("cart hides guest restock email form when email delivery is disabled and shows cancel button when saved", async () => {
  const sharedCode = fs.readFileSync(__dirname + "/static/shared.js", "utf8");
  const cartCode = fs.readFileSync(__dirname + "/static/cart.js", "utf8");
  const storage = { cart: JSON.stringify({ p2: 1 }) };
  let emailEnabled = false;

  const dom = createMockDOM([
    {
      id: "p2",
      name: "Velvet Oud",
      category: "Oriental",
      gender: "Unisex",
      size: "30 ml",
      notes: "Oud, Rose",
      description: "Rich oud",
      priceKes: 2500,
      available: false,
      stock: 0,
      images: ["img/velvet%20oud.jpeg"],
    },
  ]);

  const ctx = vm.createContext({
    document: dom,
    window: {
      location: { href: "" },
      addEventListener: () => {},
      scrollTo: () => {},
      scrollY: 0,
    },
    localStorage: {
      getItem: (k) => (k in storage ? storage[k] : null),
      setItem: (k, v) => {
        storage[k] = String(v);
      },
      removeItem: (k) => {
        delete storage[k];
      },
    },
    setTimeout: () => {},
    setInterval: () => {},
    AbortSignal,
    URLSearchParams,
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    Date,
    fetch: async (url) => {
      if (url === "/api/alerts/capabilities") {
        return {
          ok: true,
          json: async () => ({ email_enabled: emailEnabled }),
        };
      }
      return { ok: true, json: async () => ({ products: [] }) };
    },
    console,
  });

  vm.runInContext(sharedCode, ctx);
  vm.runInContext(cartCode, ctx);
  await vm.runInContext("loadAlertCapabilities()", ctx);

  const cartItemsEl = dom.getElementById("cartItems");
  assert.doesNotMatch(cartItemsEl.innerHTML, /data-restock-form/);
  assert.match(cartItemsEl.innerHTML, /sign in with Google/i);

  emailEnabled = true;
  await vm.runInContext("loadAlertCapabilities()", ctx);
  assert.match(cartItemsEl.innerHTML, /data-restock-form="p2"/);

  vm.runInContext(
    'saveGuestRestockToken("p2", { subscriptionId: "sub_1", token: "tok_1", email: "guest@example.com" }); renderCart();',
    ctx,
  );
  assert.match(cartItemsEl.innerHTML, /data-restock-cancel="p2"/);
  assert.match(cartItemsEl.innerHTML, /guest@example\.com/);

  const errCtx = vm.createContext({
    document: createMockDOM([
      {
        id: "p2",
        name: "Velvet Oud",
        category: "Oriental",
        gender: "Unisex",
        size: "30 ml",
        notes: "Oud, Rose",
        description: "Rich oud",
        priceKes: 2500,
        available: false,
        stock: 0,
        images: ["img/velvet%20oud.jpeg"],
      },
    ]),
    window: {
      location: { href: "" },
      addEventListener: () => {},
      scrollTo: () => {},
      scrollY: 0,
      BlissShopper: {
        user: { id: "usr_1", email: "shopper@example.com" },
        request: async () => ({ subscriptions: [] }),
      },
    },
    localStorage: {
      getItem: (k) => (k === "cart" ? JSON.stringify({ p2: 1 }) : null),
      setItem: () => {},
      removeItem: () => {},
    },
    setTimeout: () => {},
    setInterval: () => {},
    AbortSignal,
    URLSearchParams,
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    Date,
    fetch: async () => ({ ok: false, status: 503 }),
    console,
  });
  vm.runInContext(sharedCode, errCtx);
  vm.runInContext(cartCode, errCtx);
  await vm.runInContext("syncAccountAlertSubscriptions()", errCtx);
  assert.match(
    errCtx.document.getElementById("cartItems").innerHTML,
    /data-account-restock-sub="p2"/,
  );
  assert.doesNotMatch(
    errCtx.document.getElementById("cartItems").innerHTML,
    /restock alert active/i,
  );

  errCtx.window.BlissShopper = null;
  await vm.runInContext("loadAlertCapabilities()", errCtx);
  assert.match(
    errCtx.document.getElementById("cartItems").innerHTML,
    /data-retry-alert-caps/,
  );

  const savedErrStorage = { cart: JSON.stringify({ p2: 1 }) };
  const savedErrCtx = vm.createContext({
    document: createMockDOM([
      {
        id: "p2",
        name: "Velvet Oud",
        category: "Oriental",
        gender: "Unisex",
        size: "30 ml",
        notes: "Oud, Rose",
        description: "Rich oud",
        priceKes: 2500,
        available: false,
        stock: 0,
        images: ["img/velvet%20oud.jpeg"],
      },
    ]),
    window: {
      location: { href: "" },
      addEventListener: () => {},
      scrollTo: () => {},
      scrollY: 0,
    },
    localStorage: {
      getItem: (k) => (k in savedErrStorage ? savedErrStorage[k] : null),
      setItem: (k, v) => {
        savedErrStorage[k] = String(v);
      },
      removeItem: (k) => {
        delete savedErrStorage[k];
      },
    },
    setTimeout: () => {},
    setInterval: () => {},
    AbortSignal,
    URLSearchParams,
    Event: class {
      constructor(t) {
        this.type = t;
      }
    },
    Date,
    fetch: async () => ({ ok: false, status: 503 }),
    console,
  });
  vm.runInContext(sharedCode, savedErrCtx);
  vm.runInContext(cartCode, savedErrCtx);
  vm.runInContext(
    'saveGuestRestockToken("p2", { subscriptionId: "sub_1", token: "tok_1", email: "guest@example.com" });',
    savedErrCtx,
  );
  await vm.runInContext("loadAlertCapabilities()", savedErrCtx);
  assert.match(
    savedErrCtx.document.getElementById("cartItems").innerHTML,
    /data-restock-cancel="p2"/,
  );
  assert.doesNotMatch(
    savedErrCtx.document.getElementById("cartItems").innerHTML,
    /data-retry-alert-caps/,
  );
});
