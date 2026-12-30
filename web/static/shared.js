// --------------------
// CONFIG
// --------------------
const SHOP_WHATSAPP_NUMBER = "254796382024"; // format: 2547...

// Shared connection protection. Writes are never queued or replayed: an uncertain
// response must be checked against the server before an operator retries it.
window.BlissConnection = (() => {
  let offline = false;
  let checking = false;
  let previousFocus = null;
  const overlay = document.getElementById("offlineOverlay");
  const admin = /^\/(admin(?:\/|$)|dashboard(?:\.html)?$)/.test(
    window.location.pathname || "",
  );
  const emit = () => {
    if (typeof window.dispatchEvent === "function")
      window.dispatchEvent(new Event("bliss:connection"));
  };
  function protectButtons() {
    document.querySelectorAll("[data-mutation]").forEach((button) => {
      if (offline) {
        if (button.dataset.offlineDisabled === undefined)
          button.dataset.offlineDisabled = String(button.disabled);
        button.disabled = true;
      } else if (button.dataset.offlineDisabled !== undefined) {
        button.disabled = button.dataset.offlineDisabled === "true";
        delete button.dataset.offlineDisabled;
      }
    });
  }
  function dropped() {
    const first = !offline;
    offline = true;
    protectButtons();
    if (overlay) {
      if (first) previousFocus = document.activeElement;
      overlay.hidden = false;
      overlay.dataset.restored = "false";
      const description = document.getElementById("offlineDescription");
      if (description && admin)
        description.textContent =
          "Atelier management connection dropped. Active dashboard inputs and drafts are held safely in memory.";
      else if (description)
        description.textContent =
          "Your connection to the atelier dropped. Your cart and typed details are preserved. Reservation time continues while offline.";
      const badge = document.getElementById("offlineBadge");
      if (badge) badge.textContent = "Connection retrying...";
      if (typeof overlay.showModal === "function" && !overlay.open)
        overlay.showModal();
      if (first && typeof overlay.focus === "function") overlay.focus();
    }
    emit();
  }
  async function heartbeat() {
    if (!offline || checking) return;
    if (typeof navigator !== "undefined" && navigator.onLine === false) return;
    checking = true;
    try {
      const response = await fetch("/api/health/live", {
        cache: "no-store",
        credentials: "same-origin",
        signal: AbortSignal.timeout(2500),
      });
      const data = response.ok ? await response.json() : null;
      if (data?.status !== "alive") return;
      offline = false;
      if (overlay) overlay.dataset.restored = "true";
      const badge = document.getElementById("offlineBadge");
      if (badge) badge.textContent = "Atelier Online ✓";
      protectButtons();
      emit();
      setTimeout(() => {
        if (offline || !overlay) return;
        if (typeof overlay.close === "function") overlay.close();
        overlay.hidden = true;
        if (previousFocus?.isConnected) previousFocus.focus();
      }, 800);
    } catch {
      /* The next bounded heartbeat will retry; form DOM stays intact. */
    } finally {
      checking = false;
    }
  }
  window.addEventListener("offline", dropped);
  window.addEventListener("online", heartbeat);
  overlay?.addEventListener("cancel", (event) => {
    if (offline) event.preventDefault();
  });
  const video = document.getElementById("offlineVideo");
  video?.addEventListener("loadeddata", () => {
    if (window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) return;
    video.hidden = false;
    const fallback = document.getElementById("offlineAtomizer");
    if (fallback) fallback.hidden = true;
  });
  video?.addEventListener("error", () => {
    video.hidden = true;
    const fallback = document.getElementById("offlineAtomizer");
    if (fallback) fallback.hidden = false;
  });
  if (typeof navigator !== "undefined" && navigator.onLine === false) dropped();
  setInterval(heartbeat, 3000);
  return {
    get offline() {
      return offline;
    },
    dropped,
    heartbeat,
    protectButtons,
  };
})();

// --------------------
// PRODUCTS
// --------------------
let PRODUCTS = [];
let catalogState = "loading";
let catalogLoadedAt = 0;
const CATALOG_MAX_AGE_MS = 60000;

function catalogFresh() {
  return (
    catalogState === "ready" &&
    Date.now() - catalogLoadedAt < CATALOG_MAX_AGE_MS
  );
}
function cartAvailable() {
  return (
    catalogFresh() &&
    Object.entries(cart).every(
      ([id, qty]) =>
        Number.isInteger(qty) &&
        qty > 0 &&
        qty <= 100 &&
        getProduct(id)?.available === true &&
        (!Number.isInteger(getProduct(id)?.stock) ||
          qty <= getProduct(id).stock),
    )
  );
}
function escapeHTML(value) {
  return String(value).replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        c
      ],
  );
}
async function loadCatalog() {
  if (window.BlissConnection.offline) return;
  if (PRODUCTS.length === 0) {
    catalogState = "loading";
  }
  try {
    const response = await fetch(`/api/catalog`, {
      cache: "no-store",
      signal: AbortSignal.timeout(15000),
    });
    if (!response.ok) {
      if (response.status >= 500) window.BlissConnection.dropped();
      throw new Error("Catalog unavailable");
    }
    const data = await response.json();
    if (!Array.isArray(data.products) || !data.products.length)
      throw new Error("Invalid catalog");
    const ids = new Set();
    const safe = data.products.map((p) => {
      if (
        !/^p[0-9]+$/.test(p.id) ||
        ids.has(p.id) ||
        !Number.isSafeInteger(p.priceKes) ||
        p.priceKes <= 0 ||
        typeof p.available !== "boolean" ||
        !Array.isArray(p.images)
      )
        throw new Error("Invalid product");
      ids.add(p.id);
      const item = { ...p };
      for (const field of [
        "name",
        "category",
        "gender",
        "size",
        "notes",
        "description",
      ]) {
        if (typeof p[field] !== "string")
          throw new Error("Invalid product field");
      }
      item.images = p.images.map((url) => {
        if (
          typeof url !== "string" ||
          !/^img\/[a-zA-Z0-9% ._-]+\.jpeg$/.test(url)
        )
          throw new Error("Invalid media path");
        return url;
      });
      return item;
    });
    PRODUCTS = safe;
    catalogState = "ready";
    catalogLoadedAt = Date.now();
    notifyRestockedProducts();
  } catch (error) {
    if (error instanceof TypeError || error.name === "TimeoutError")
      window.BlissConnection.dropped();
    if (PRODUCTS.length > 0) {
      catalogState = "stale";
    } else {
      PRODUCTS = [];
      catalogState = "unavailable";
    }
    setTimeout(loadCatalog, 1500);
  }
  document.dispatchEvent(new Event("catalogUpdated"));
}
// Refresh availability and prices; no browser-persisted price fallback.
function initEmbeddedCatalog() {
  const el = document.getElementById("catalogData");
  if (!el) return;
  try {
    const raw = JSON.parse(el.textContent);
    if (Array.isArray(raw) && raw.length > 0) {
      PRODUCTS = raw;
      catalogState = "ready";
      catalogLoadedAt = Date.now();
    }
  } catch {}
}
initEmbeddedCatalog();
setTimeout(loadCatalog, 0);
setInterval(loadCatalog, 30000);
window.addEventListener("online", loadCatalog);
window.addEventListener("bliss:connection", () => {
  if (!window.BlissConnection.offline) loadCatalog();
});

// --------------------
// PERSISTENCE
// --------------------
function loadCart() {
  try {
    const saved = JSON.parse(localStorage.getItem("cart") || "{}");
    if (!saved || Array.isArray(saved) || typeof saved !== "object") return {};
    return Object.fromEntries(
      Object.entries(saved).filter(
        ([id, qty]) =>
          /^p[0-9]+$/.test(id) &&
          Number.isInteger(qty) &&
          qty > 0 &&
          qty <= 100,
      ),
    );
  } catch {
    return {};
  }
}
function saveCart(c) {
  localStorage.setItem("cart", JSON.stringify(c));
}
function loadOrders() {
  try {
    return JSON.parse(localStorage.getItem("orders") || "[]");
  } catch {
    return [];
  }
}
function saveOrders(o) {
  localStorage.setItem("orders", JSON.stringify(o));
}

// --------------------
// STATE
// --------------------
let cart = loadCart();
let orders = loadOrders();

// --------------------
// HELPERS
// --------------------
function formatKes(n) {
  return String(n);
}

function getProduct(id) {
  return PRODUCTS.find((p) => p.id === id);
}

function cartCount() {
  return Object.values(cart).reduce((a, b) => a + b, 0);
}

function cartTotal() {
  let total = 0;
  for (const [id, qty] of Object.entries(cart)) {
    const p = getProduct(id);
    if (p) total += p.priceKes * qty;
  }
  return total;
}

function buildWhatsAppMessage(extraLines = []) {
  const items = Object.entries(cart)
    .map(([id, qty]) => {
      const p = getProduct(id);
      return p
        ? `- ${p.name} (${p.size}) x${qty} = KES ${p.priceKes * qty}`
        : "";
    })
    .filter(Boolean);

  const msg = ["Hi, I want to order:", ...items, ...extraLines].join("\n");
  return `https://wa.me/${SHOP_WHATSAPP_NUMBER}?text=${encodeURIComponent(msg)}`;
}

// --------------------
// CART OPS
// (each mutates state, saves, then fires "cartUpdated")
// --------------------
// --------------------
// CART TOAST NOTIFICATION
// --------------------
function showCartToast(message, rawText = false) {
  let toast = document.getElementById("cart-toast");
  if (!toast) {
    toast = document.createElement("div");
    toast.id = "cart-toast";
    toast.className = "cart-toast";
    toast.innerHTML =
      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="14" height="14" fill="currentColor"><path d="M20.28 5.72a.75.75 0 0 0-1.06 0L9 15.94 4.78 11.72a.75.75 0 0 0-1.06 1.06l4.75 4.75a.75.75 0 0 0 1.06 0l10.75-10.75a.75.75 0 0 0 0-1.06Z"/></svg>` +
      `<span></span>`;
    document.body.appendChild(toast);
  }
  toast.querySelector("span").textContent = rawText
    ? message
    : message + " added to cart";
  if (toast._t) clearTimeout(toast._t);
  toast.classList.add("visible");
  toast._t = setTimeout(() => toast.classList.remove("visible"), 3200);
}

function trackFunnel(eventType, productId, eventId) {
  try {
    let sid = sessionStorage.getItem("bliss.funnel.session");
    if (!sid) {
      sid =
        typeof crypto !== "undefined" && crypto.randomUUID
          ? crypto.randomUUID()
          : "s-" + Date.now() + "-" + Math.random().toString(36).slice(2);
      sessionStorage.setItem("bliss.funnel.session", sid);
    }
    const eid =
      eventId ||
      (typeof crypto !== "undefined" && crypto.randomUUID
        ? crypto.randomUUID()
        : "e-" + Date.now() + "-" + Math.random().toString(36).slice(2));
    fetch("/api/events/funnel", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        event_id: eid,
        session_id: sid,
        event_type: eventType,
        product_id: productId || "",
      }),
      keepalive: true,
    }).catch(() => {});
  } catch {}
}

const RESTOCK_WATCH_KEY = "bliss_restock_watch";

function loadRestockWatch() {
  try {
    const raw = JSON.parse(localStorage.getItem(RESTOCK_WATCH_KEY) || "[]");
    if (!Array.isArray(raw)) return [];
    const seen = new Set();
    return raw.filter((id) => {
      if (typeof id !== "string" || !id || seen.has(id)) return false;
      seen.add(id);
      return true;
    });
  } catch {
    return [];
  }
}

function saveRestockWatch(ids) {
  try {
    localStorage.setItem(RESTOCK_WATCH_KEY, JSON.stringify(ids));
  } catch {}
}

function watchRestock(id) {
  const list = loadRestockWatch();
  if (!list.includes(id)) {
    list.push(id);
    saveRestockWatch(list);
  }
}

function unwatchRestock(id) {
  const list = loadRestockWatch();
  if (list.includes(id)) {
    saveRestockWatch(list.filter((item) => item !== id));
  }
}

function notifyRestockedProducts() {
  const watched = loadRestockWatch();
  if (watched.length === 0) return [];
  const restocked = [];
  const remaining = [];
  for (const id of watched) {
    const p = getProduct(id);
    if (
      p &&
      p.available === true &&
      (!Number.isInteger(p.stock) || p.stock > 0)
    ) {
      restocked.push(p);
    } else {
      remaining.push(id);
    }
  }
  if (restocked.length === 0) return [];
  saveRestockWatch(remaining);
  const names = restocked.map((p) => p.name).join(", ");
  showCartToast(`Back in stock: ${names} ready for checkout`, true);
  if (
    typeof Notification !== "undefined" &&
    Notification.permission === "granted"
  ) {
    try {
      new Notification("Bliss Atelier Restock", {
        body: `${names} is now back in stock.`,
      });
    } catch {}
  }
  if (
    typeof document !== "undefined" &&
    typeof document.dispatchEvent === "function" &&
    typeof CustomEvent !== "undefined"
  ) {
    document.dispatchEvent(
      new CustomEvent("restockAvailable", { detail: { products: restocked } }),
    );
  }
  return restocked;
}

async function subscribeRestockAlert(productId, email = "") {
  if (!productId) return null;
  const shop = typeof window !== "undefined" ? window.BlissShopper : null;
  const payload = { product_id: productId };
  if (email && String(email).trim()) {
    payload.email = String(email).trim();
  }
  if (shop && shop.user && typeof shop.request === "function") {
    const res = await shop.request("/alerts/restock", {
      method: "POST",
      body: JSON.stringify(payload),
    });
    document.dispatchEvent(new Event("alertsUpdated"));
    return res;
  }
  if (!payload.email) {
    return null;
  }
  const response = await fetch("/api/alerts/restock", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw new Error(data.error || "Could not register restock alert");
  }
  return data;
}

let alertBadgeSeq = 0;

async function syncAccountAlertBadge() {
  const badges = document.querySelectorAll("[data-alerts-count]");
  if (!badges.length) return;
  const seq = ++alertBadgeSeq;
  const shop = typeof window !== "undefined" ? window.BlissShopper : null;
  const expectedUserId = shop?.user?.id || "";
  if (!shop || !shop.user || typeof shop.request !== "function") {
    badges.forEach((el) => {
      el.textContent = "0";
      el.hidden = true;
    });
    return;
  }
  try {
    const data = await shop.request("/account/alerts");
    const currentShop =
      typeof window !== "undefined" ? window.BlissShopper : null;
    if (
      seq !== alertBadgeSeq ||
      (currentShop?.user?.id || "") !== expectedUserId
    ) {
      return;
    }
    const count = Number(data?.unread_count || 0);
    badges.forEach((el) => {
      el.textContent = String(count);
      el.hidden = count <= 0;
    });
  } catch {}
}

const alertCapabilities = {
  emailEnabled: false,
  loaded: false,
  error: false,
};

async function loadAlertCapabilities() {
  if (typeof fetch !== "function") return alertCapabilities;
  try {
    const response = await fetch("/api/alerts/capabilities", {
      cache: "no-store",
      credentials: "same-origin",
      signal: AbortSignal.timeout(5000),
    });
    if (!response.ok) {
      alertCapabilities.loaded = false;
      alertCapabilities.error = true;
      alertCapabilities.emailEnabled = false;
    } else {
      const data = await response.json();
      alertCapabilities.emailEnabled = Boolean(data?.email_enabled);
      alertCapabilities.loaded = true;
      alertCapabilities.error = false;
    }
  } catch {
    alertCapabilities.loaded = false;
    alertCapabilities.error = true;
    alertCapabilities.emailEnabled = false;
  }
  if (
    typeof document !== "undefined" &&
    typeof document.dispatchEvent === "function"
  ) {
    document.dispatchEvent(new Event("alertsCapabilitiesLoaded"));
  }
  return alertCapabilities;
}

async function checkGuestRestockAlertStatus(subscriptionId, token) {
  if (!subscriptionId || !token || typeof fetch !== "function") {
    return null;
  }
  const params = new URLSearchParams({ id: subscriptionId, token });
  const response = await fetch(
    `/api/alerts/restock/unsubscribe?${params.toString()}`,
    {
      headers: { Accept: "application/json" },
      cache: "no-store",
    },
  );
  if (response.status === 400) {
    return { active: false };
  }
  if (!response.ok) {
    throw new Error("Could not check restock alert status");
  }
  return response.json();
}

async function cancelGuestRestockAlert(subscriptionId, token) {
  if (!subscriptionId || !token) {
    throw new Error("Missing unsubscribe token");
  }
  const response = await fetch("/api/alerts/restock/unsubscribe", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      subscription_id: subscriptionId,
      token,
    }),
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw new Error(data.error || "Could not cancel restock alert");
  }
  return data;
}

if (typeof window !== "undefined") {
  window.BlissAlertCapabilities = alertCapabilities;
  window.subscribeRestockAlert = subscribeRestockAlert;
  window.cancelGuestRestockAlert = cancelGuestRestockAlert;
  window.checkGuestRestockAlertStatus = checkGuestRestockAlertStatus;
  window.loadAlertCapabilities = loadAlertCapabilities;
  window.addEventListener("bliss:identity", syncAccountAlertBadge);
}
if (typeof document !== "undefined") {
  document.addEventListener("alertsUpdated", syncAccountAlertBadge);
}
setTimeout(loadAlertCapabilities, 0);

function addToCart(id) {
  const p = getProduct(id);
  if (!catalogFresh() || !p) return;
  const isAvailable = p.available === true;
  const maxQty = isAvailable ? Math.min(p.stock ?? 100, 100) : 100;
  if ((cart[id] || 0) >= maxQty) return;
  cart[id] = (cart[id] || 0) + 1;
  saveCart(cart);
  document.dispatchEvent(new Event("cartUpdated"));
  if (isAvailable) {
    trackFunnel("cart_add", id);
    showCartToast(p.name);
  } else {
    watchRestock(id);
    if (
      typeof Notification !== "undefined" &&
      Notification.permission === "default" &&
      typeof Notification.requestPermission === "function"
    ) {
      try {
        Notification.requestPermission().catch(() => {});
      } catch {}
    }
    const shop = typeof window !== "undefined" ? window.BlissShopper : null;
    if (shop && shop.user) {
      showCartToast(`${p.name} added to cart — saving restock alert...`, true);
      subscribeRestockAlert(id)
        .then(() => {
          showCartToast(
            `${p.name} added to cart — restock alert saved for your account`,
            true,
          );
        })
        .catch(() => {
          showCartToast(
            `${p.name} added to cart — could not save restock alert; retry in Cart`,
            true,
          );
        });
    } else if (alertCapabilities.error) {
      showCartToast(
        `${p.name} added to cart — open Cart to configure restock alerts`,
        true,
      );
    } else if (alertCapabilities.loaded && alertCapabilities.emailEnabled) {
      showCartToast(
        `${p.name} added to cart — add your email in Cart for restock alerts`,
        true,
      );
    } else {
      showCartToast(
        `${p.name} added to cart — sign in with Google for restock alerts`,
        true,
      );
    }
  }
}

function setQty(id, qty) {
  const p = getProduct(id);
  const maxQty = p?.available === true ? Math.min(p.stock ?? 100, 100) : 100;
  if (qty > maxQty) return;
  if (qty > (cart[id] || 0) && (!catalogFresh() || !p)) return;
  if (!Number.isInteger(qty)) return;
  if (qty <= 0) {
    delete cart[id];
    unwatchRestock(id);
  } else {
    cart[id] = qty;
  }
  saveCart(cart);
  document.dispatchEvent(new Event("cartUpdated"));
}

function clearCart() {
  cart = {};
  saveCart(cart);
  saveRestockWatch([]);
  document.dispatchEvent(new Event("cartUpdated"));
}

// --------------------
// CART BADGES & NAVIGATION
// --------------------
function updateCartBadges() {
  const count = cartCount();
  document.querySelectorAll("[data-cart-count]").forEach((el) => {
    el.textContent = String(count);
  });
}
document.addEventListener("cartUpdated", updateCartBadges);
updateCartBadges();

document.querySelectorAll("[data-open-cart]").forEach((btn) => {
  btn.addEventListener("click", () => {
    window.location.href = "/cart";
  });
});

// --------------------
// PRIVACY NOTICE MODAL
// --------------------
(() => {
  const trigger = document.getElementById("privacyNoticeTrigger");
  const modal = document.getElementById("privacyModal");
  const closeBtn = document.getElementById("privacyModalClose");
  if (!trigger || !modal || !closeBtn) return;

  const closeModal = () => {
    modal.hidden = true;
    trigger.focus();
  };

  trigger.addEventListener("click", () => {
    modal.hidden = false;
    closeBtn.focus();
  });
  closeBtn.addEventListener("click", closeModal);
  modal.addEventListener("click", (e) => {
    if (e.target === modal) closeModal();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !modal.hidden) closeModal();
  });
})();

const WISHLIST_STORAGE_KEY = "bliss_wishlist";

function loadWishlist() {
  try {
    const saved = JSON.parse(
      localStorage.getItem(WISHLIST_STORAGE_KEY) || "[]",
    );
    if (!Array.isArray(saved)) return [];
    const seen = new Set();
    return saved.filter((id) => {
      if (typeof id !== "string" || !/^p[0-9]+$/.test(id) || seen.has(id))
        return false;
      seen.add(id);
      return true;
    });
  } catch {
    return [];
  }
}

function saveWishlist(list) {
  localStorage.setItem(WISHLIST_STORAGE_KEY, JSON.stringify(list));
}

let wishlist = loadWishlist();

function getWishlist() {
  return wishlist.slice();
}

function isWishlisted(id) {
  return wishlist.includes(id);
}

function wishlistCount() {
  return wishlist.length;
}

function toggleWishlist(id) {
  if (typeof id !== "string" || !/^p[0-9]+$/.test(id)) return false;
  if (wishlist.includes(id)) {
    wishlist = wishlist.filter((item) => item !== id);
  } else {
    wishlist = [...wishlist, id];
  }
  saveWishlist(wishlist);
  document.dispatchEvent(new Event("wishlistUpdated"));
  return wishlist.includes(id);
}

function removeFromWishlist(id) {
  if (!wishlist.includes(id)) return;
  wishlist = wishlist.filter((item) => item !== id);
  saveWishlist(wishlist);
  document.dispatchEvent(new Event("wishlistUpdated"));
}

function clearWishlist() {
  wishlist = [];
  saveWishlist(wishlist);
  document.dispatchEvent(new Event("wishlistUpdated"));
}

function updateWishlistBadges() {
  const count = wishlistCount();
  document.querySelectorAll("[data-wishlist-count]").forEach((el) => {
    el.textContent = String(count);
  });
}

function syncWishlistButtons() {
  document.querySelectorAll("[data-wishlist-toggle]").forEach((btn) => {
    const id = btn.dataset.wishlistToggle || "";
    const active = isWishlisted(id);
    btn.setAttribute("aria-pressed", active ? "true" : "false");
    btn.classList.toggle("is-wishlisted", active);
  });
}

document.addEventListener("click", (e) => {
  const btn = e.target.closest?.("[data-wishlist-toggle]");
  if (!btn) return;
  e.preventDefault();
  e.stopPropagation();
  const id = btn.dataset.wishlistToggle;
  if (id) toggleWishlist(id);
});

document.addEventListener("wishlistUpdated", () => {
  updateWishlistBadges();
  syncWishlistButtons();
});
document.addEventListener("catalogUpdated", syncWishlistButtons);
updateWishlistBadges();
syncWishlistButtons();
