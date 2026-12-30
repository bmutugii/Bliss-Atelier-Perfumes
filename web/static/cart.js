// --------------------
// DOM (cart page)
// --------------------
const cartItemsEl = document.getElementById("cartItems");
const cartTotalEl = document.getElementById("cartTotal");
const clearCartBtn = document.getElementById("clearCartBtn");
const toCheckoutBtn = document.getElementById("toCheckoutBtn");
const backToTopBtn = document.getElementById("backToTopBtn");
const whatsappLink = document.getElementById("whatsappLink");

// --------------------
// RENDER CART
// --------------------
const GUEST_RESTOCK_TOKENS_KEY = "bliss_guest_restock_tokens";

function loadGuestRestockTokens() {
  try {
    const raw = JSON.parse(
      localStorage.getItem(GUEST_RESTOCK_TOKENS_KEY) || "{}",
    );
    if (!raw || Array.isArray(raw) || typeof raw !== "object") return {};
    return raw;
  } catch {
    return {};
  }
}

function saveGuestRestockToken(productId, entry) {
  try {
    const map = loadGuestRestockTokens();
    if (!entry) {
      delete map[productId];
    } else {
      map[productId] = entry;
    }
    localStorage.setItem(GUEST_RESTOCK_TOKENS_KEY, JSON.stringify(map));
  } catch {}
}

let accountAlertsState = {
  userId: "",
  loaded: false,
  loading: false,
  error: false,
  productIds: new Set(),
};
let accountAlertsSeq = 0;
let reconciledGuestKeys = new Set();

async function syncAccountAlertSubscriptions() {
  const shop = typeof window !== "undefined" ? window.BlissShopper : null;
  const userId = shop?.user?.id || "";
  if (!userId || typeof shop.request !== "function") {
    accountAlertsSeq++;
    accountAlertsState = {
      userId: "",
      loaded: false,
      loading: false,
      error: false,
      productIds: new Set(),
    };
    return accountAlertsState;
  }
  const seq = ++accountAlertsSeq;
  accountAlertsState = {
    userId,
    loaded: accountAlertsState.userId === userId && accountAlertsState.loaded,
    loading: true,
    error: false,
    productIds:
      accountAlertsState.userId === userId
        ? accountAlertsState.productIds
        : new Set(),
  };
  try {
    const data = await shop.request("/account/alerts");
    const currentUserId =
      (typeof window !== "undefined" ? window.BlissShopper?.user?.id : "") ||
      "";
    if (seq !== accountAlertsSeq || currentUserId !== userId) {
      return accountAlertsState;
    }
    const ids = new Set(
      (Array.isArray(data?.subscriptions) ? data.subscriptions : [])
        .map((sub) => sub?.product_id)
        .filter(Boolean),
    );
    accountAlertsState = {
      userId,
      loaded: true,
      loading: false,
      error: false,
      productIds: ids,
    };
  } catch {
    const currentUserId =
      (typeof window !== "undefined" ? window.BlissShopper?.user?.id : "") ||
      "";
    if (seq !== accountAlertsSeq || currentUserId !== userId) {
      return accountAlertsState;
    }
    accountAlertsState = {
      userId,
      loaded: false,
      loading: false,
      error: true,
      productIds: new Set(),
    };
  }
  renderCart();
  return accountAlertsState;
}

async function reconcileGuestRestockTokens() {
  if (typeof checkGuestRestockAlertStatus !== "function") return;
  const tokens = loadGuestRestockTokens();
  let changed = false;
  for (const [productId, entry] of Object.entries(tokens)) {
    if (!entry?.subscriptionId || !entry?.token) continue;
    const key = `${productId}:${entry.subscriptionId}`;
    if (reconciledGuestKeys.has(key)) continue;
    reconciledGuestKeys.add(key);
    try {
      const status = await checkGuestRestockAlertStatus(
        entry.subscriptionId,
        entry.token,
      );
      if (status && status.active === false) {
        saveGuestRestockToken(productId, null);
        changed = true;
      }
    } catch {
      reconciledGuestKeys.delete(key);
    }
  }
  if (changed) renderCart();
}

function renderCart() {
  if (catalogState !== "ready") {
    if (cartItemsEl)
      cartItemsEl.textContent =
        catalogState === "loading"
          ? "Loading current prices..."
          : "Current prices unavailable. Please try again shortly.";
    if (cartTotalEl) cartTotalEl.textContent = "-";
    if (toCheckoutBtn) toCheckoutBtn.disabled = true;
    return;
  }
  const count = cartCount();
  const total = cartTotal();

  // Update count badges
  document.querySelectorAll("[data-cart-count]").forEach((el) => {
    el.textContent = String(count);
  });

  // Update total
  if (cartTotalEl) cartTotalEl.textContent = formatKes(total);

  // Toggle checkout button
  if (toCheckoutBtn) {
    toCheckoutBtn.disabled = count === 0 || !cartAvailable();
    toCheckoutBtn.classList.toggle("opacity-40", count === 0);
    toCheckoutBtn.classList.toggle("cursor-not-allowed", count === 0);
  }

  // Toggle clear button
  if (clearCartBtn) {
    clearCartBtn.disabled = count === 0;
    clearCartBtn.classList.toggle("opacity-40", count === 0);
    clearCartBtn.classList.toggle("cursor-not-allowed", count === 0);
  }

  // WhatsApp link
  if (whatsappLink) {
    whatsappLink.href =
      count === 0
        ? `https://wa.me/${SHOP_WHATSAPP_NUMBER}?text=${encodeURIComponent("Hi, I want to ask about your perfumes.")}`
        : buildWhatsAppMessage(["My location:", "Preferred delivery time:"]);
  }

  // Render items
  if (!cartItemsEl) return;

  const entries = Object.entries(cart);

  if (entries.length === 0) {
    cartItemsEl.innerHTML = `
      <div class="text-center py-16 space-y-5">
        <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" class="w-12 h-12 mx-auto text-[#72634e]" fill="currentColor">
          <path d="M7 4h-.75a.75.75 0 0 0 0 1.5h.53l.63 2.52L9 14.25A2.25 2.25 0 0 0 11.2 16h5.18a2.25 2.25 0 0 0 2.2-1.75l1.2-5.4A1.25 1.25 0 0 0 18.56 7H8.75L8.2 4.98A1.5 1.5 0 0 0 7 4Zm3.05 4.5h8.51l-1.2 5.4a.75.75 0 0 1-.73.6h-5.18a.75.75 0 0 1-.73-.6L10.05 8.5ZM10 19.25a1.25 1.25 0 1 1-2.5 0 1.25 1.25 0 0 1 2.5 0Zm8 0a1.25 1.25 0 1 1-2.5 0 1.25 1.25 0 0 1 2.5 0Z" />
        </svg>
        <p class="text-[#c9bfb1] text-base">Your cart is empty.</p>
        <a href="/" class="inline-block px-6 py-3 rounded-[10px] gold-btn text-sm font-semibold">
          Browse Collection
        </a>
      </div>`;
    return;
  }

  cartItemsEl.innerHTML = entries
    .map(([id, qty]) => {
      const p = getProduct(id);
      if (!p) return "";
      const shop = typeof window !== "undefined" ? window.BlissShopper : null;
      const isSignedIn = Boolean(shop && shop.user);
      const userId = shop?.user?.id || "";
      const caps =
        typeof window !== "undefined" ? window.BlissAlertCapabilities : null;
      const emailEnabled = Boolean(caps && caps.loaded && caps.emailEnabled);
      const capsError = Boolean(caps && caps.error);
      const hasConfirmedAccountAlert =
        isSignedIn &&
        accountAlertsState.userId === userId &&
        accountAlertsState.loaded &&
        accountAlertsState.productIds.has(id);
      const guestTokens = loadGuestRestockTokens();
      const savedGuest = guestTokens[id];
      const restockNotice = !p.available
        ? isSignedIn
          ? hasConfirmedAccountAlert
            ? `<div class="text-xs text-[#d9ac54] mt-1">Out of stock — restock alert active for your account (<a href="/account#alerts" class="underline">manage</a>)</div>`
            : `<div class="mt-2 flex flex-wrap items-center gap-2 text-xs text-[#d9ac54]">
                <span>Out of stock</span>
                <button type="button" class="px-3 py-1 rounded-[8px] border border-[#c8a96e] text-xs text-[#e6cfa9] hover:bg-[#514534]" data-account-restock-sub="${escapeHTML(id)}">Notify me</button>
                <span data-account-restock-status role="status"></span>
              </div>`
          : savedGuest && savedGuest.subscriptionId && savedGuest.token
            ? `<div class="mt-2 flex flex-wrap items-center gap-2 text-xs text-[#d9ac54]" data-restock-saved="${escapeHTML(id)}">
                <span>Restock alert saved for ${escapeHTML(savedGuest.email || "your email")}</span>
                <button type="button" class="px-2.5 py-0.5 rounded-[8px] border border-[#72634e] text-[#e6cfa9] hover:bg-[#514534]" data-restock-cancel="${escapeHTML(id)}">Cancel alert</button>
                <span data-restock-cancel-status role="status"></span>
              </div>`
            : capsError
              ? `<div class="mt-2 flex flex-wrap items-center gap-2 text-xs text-[#d9ac54]">
                  <span>Out of stock — could not check email alert availability.</span>
                  <button type="button" class="px-2.5 py-0.5 rounded-[8px] border border-[#72634e] text-[#e6cfa9] hover:bg-[#514534]" data-retry-alert-caps>Retry</button>
                </div>`
              : !emailEnabled
                ? `<div class="text-xs text-[#d9ac54] mt-1">Out of stock — <a href="/api/auth/google?return_url=/cart" class="underline">sign in with Google</a> for restock alerts in your account</div>`
                : `<form class="mt-2 flex flex-wrap items-center gap-2" data-restock-form="${escapeHTML(id)}">
                    <input type="email" required maxlength="254" placeholder="Email for restock alert" aria-label="Email for restock alert for ${escapeHTML(p.name)}" class="atelier-input rounded-[8px] px-2.5 py-1 text-xs bg-[#1c1813] border border-[#72634e] text-[#faf7f2] w-52"/>
                    <button type="submit" class="px-3 py-1 rounded-[8px] border border-[#c8a96e] text-xs text-[#e6cfa9] hover:bg-[#514534]">Notify me</button>
                    <span class="text-xs text-[#d9ac54]" data-restock-status role="status"></span>
                  </form>`
        : "";
      return `
      <div class="atelier-card rounded-[14px] p-4 flex items-center justify-between gap-3 border border-[#4b4032] bg-[#241f19]">
        <div class="min-w-0">
          <div class="font-medium text-[#faf7f2] truncate">${escapeHTML(p.name)}</div>
          <div class="text-sm text-[#e6cfa9]">${escapeHTML(p.size)} • KES ${formatKes(p.priceKes)}</div>
          <div class="text-xs text-[#c8bba7]">${escapeHTML(p.gender ?? "Unisex")} • ${escapeHTML(p.category)} • ${escapeHTML(p.notes)}</div>
          ${restockNotice}
        </div>

        <div class="flex items-center gap-2 shrink-0">
          <button aria-label="Decrease quantity for ${escapeHTML(p.name)}" class="px-3 py-1 rounded-[8px] border border-[#72634e] bg-[#241f19] text-[#faf7f2] hover:bg-[#514534]" data-dec="${id}">−</button>
          <input
            aria-label="Quantity for ${escapeHTML(p.name)}"
            class="w-14 text-center atelier-input rounded-[8px] py-1 text-sm bg-[#1c1813] border border-[#72634e] text-[#faf7f2]"
            type="number"
            min="1"
            value="${qty}"
            data-qty="${id}"
          />
          <button aria-label="Increase quantity for ${escapeHTML(p.name)}" class="px-3 py-1 rounded-[8px] border border-[#72634e] bg-[#241f19] text-[#faf7f2] hover:bg-[#514534]" data-inc="${id}">+</button>
        </div>
      </div>`;
    })
    .join("");

  document
    .querySelectorAll("[data-dec]")
    .forEach((b) =>
      b.addEventListener("click", () =>
        setQty(b.dataset.dec, (cart[b.dataset.dec] || 1) - 1),
      ),
    );
  document
    .querySelectorAll("[data-inc]")
    .forEach((b) =>
      b.addEventListener("click", () =>
        setQty(b.dataset.inc, (cart[b.dataset.inc] || 1) + 1),
      ),
    );
  document
    .querySelectorAll("[data-qty]")
    .forEach((inp) =>
      inp.addEventListener("change", () =>
        setQty(inp.dataset.qty, Number(inp.value || 1)),
      ),
    );
  document.querySelectorAll("[data-restock-form]").forEach((form) => {
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      const id = form.dataset.restockForm;
      const input = form.querySelector('input[type="email"]');
      const statusEl = form.querySelector("[data-restock-status]");
      const email = input?.value?.trim() || "";
      if (!email || typeof subscribeRestockAlert !== "function") return;
      if (statusEl) statusEl.textContent = "Saving...";
      try {
        const res = await subscribeRestockAlert(id, email);
        if (res?.unsubscribe_token && res?.subscription?.id) {
          saveGuestRestockToken(id, {
            subscriptionId: res.subscription.id,
            token: res.unsubscribe_token,
            email: res.subscription.email || email,
          });
          renderCart();
          return;
        }
        if (statusEl) {
          statusEl.textContent =
            res?.status === "already_subscribed"
              ? "Alert already active for this email."
              : "Alert saved — we will notify you.";
        }
        if (input) input.value = "";
      } catch (err) {
        if (statusEl) {
          statusEl.textContent = err.message || "Could not save alert.";
        }
      }
    });
  });
  document.querySelectorAll("[data-account-restock-sub]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const id = btn.dataset.accountRestockSub;
      const statusEl = btn.parentElement?.querySelector(
        "[data-account-restock-status]",
      );
      if (!id || typeof subscribeRestockAlert !== "function") return;
      btn.disabled = true;
      if (statusEl) statusEl.textContent = "Saving...";
      try {
        await subscribeRestockAlert(id);
        await syncAccountAlertSubscriptions();
      } catch (err) {
        btn.disabled = false;
        if (statusEl) {
          statusEl.textContent = err.message || "Could not save alert.";
        }
      }
    });
  });
  document.querySelectorAll("[data-retry-alert-caps]").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (typeof loadAlertCapabilities === "function") {
        btn.disabled = true;
        loadAlertCapabilities();
      }
    });
  });
  document.querySelectorAll("[data-restock-cancel]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const id = btn.dataset.restockCancel;
      const saved = loadGuestRestockTokens()[id];
      const statusEl = btn.parentElement?.querySelector(
        "[data-restock-cancel-status]",
      );
      if (
        !saved?.subscriptionId ||
        !saved?.token ||
        typeof cancelGuestRestockAlert !== "function"
      ) {
        saveGuestRestockToken(id, null);
        renderCart();
        return;
      }
      btn.disabled = true;
      if (statusEl) statusEl.textContent = "Cancelling...";
      try {
        await cancelGuestRestockAlert(saved.subscriptionId, saved.token);
        saveGuestRestockToken(id, null);
        renderCart();
      } catch (err) {
        btn.disabled = false;
        if (statusEl) {
          statusEl.textContent = err.message || "Could not cancel alert.";
        }
      }
    });
  });
}

// --------------------
// NAVIGATION
// --------------------
toCheckoutBtn?.addEventListener("click", () => {
  if (cartCount() === 0 || !cartAvailable()) return;
  window.location.href = "/checkout";
});

clearCartBtn?.addEventListener("click", () => {
  if (cartCount() === 0 || !cartAvailable()) return;
  clearCart();
});

// --------------------
// BACK TO TOP
// --------------------
function updateBackToTopVisibility() {
  if (!backToTopBtn) return;
  if (window.scrollY > 220) {
    backToTopBtn.classList.add("visible");
  } else {
    backToTopBtn.classList.remove("visible");
  }
}

backToTopBtn?.addEventListener("click", () =>
  window.scrollTo({ top: 0, behavior: "smooth" }),
);
window.addEventListener("scroll", updateBackToTopVisibility, { passive: true });

// --------------------
// REACT TO CART CHANGES
// --------------------
document.addEventListener("cartUpdated", renderCart);

// --------------------
// INIT
// --------------------
renderCart();
updateBackToTopVisibility();

document.addEventListener("catalogUpdated", renderCart);
document.addEventListener("alertsCapabilitiesLoaded", () => {
  reconcileGuestRestockTokens();
  renderCart();
});
document.addEventListener("alertsUpdated", syncAccountAlertSubscriptions);
window.addEventListener("bliss:identity", () => {
  syncAccountAlertSubscriptions();
  renderCart();
});
syncAccountAlertSubscriptions();
