const ACCOUNT_ADDRESSES_KEY = "bliss_delivery_addresses";
const ACCOUNT_PREFS_KEY = "bliss_account_preferences";

function getAccountStorageScope(user) {
  return user && user.id ? user.id : "guest";
}

function readScopedStore(storageKey) {
  try {
    const raw = localStorage.getItem(storageKey);
    const parsed = raw ? JSON.parse(raw) : {};
    return parsed && typeof parsed === "object" ? parsed : {};
  } catch {
    return {};
  }
}

function writeScopedStore(storageKey, store) {
  try {
    localStorage.setItem(storageKey, JSON.stringify(store));
  } catch {
    throw new Error(
      "Browser storage is unavailable; could not save on this device.",
    );
  }
}

function loadSavedAddresses(scope = "guest") {
  const store = readScopedStore(ACCOUNT_ADDRESSES_KEY);
  return Array.isArray(store[scope]) ? store[scope] : [];
}

function saveAddress(address, scope = "guest") {
  const label = String(address?.label || "").trim();
  const recipient = String(address?.recipient || "").trim();
  const phone = String(address?.phone || "").trim();
  const area = String(address?.area || "").trim();
  const notes = String(address?.notes || "").trim();
  if (!label || !recipient || !phone || !area) {
    return loadSavedAddresses(scope);
  }
  const store = readScopedStore(ACCOUNT_ADDRESSES_KEY);
  const current = Array.isArray(store[scope]) ? [...store[scope]] : [];
  const makeDefault = Boolean(address?.isDefault) || current.length === 0;
  const next = current.map((item) =>
    makeDefault ? { ...item, isDefault: false } : item,
  );
  next.unshift({
    id:
      address.id ||
      `addr_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`,
    label,
    recipient,
    phone,
    area,
    notes,
    isDefault: makeDefault,
  });
  store[scope] = next;
  writeScopedStore(ACCOUNT_ADDRESSES_KEY, store);
  return next;
}

function setDefaultAddress(addressId, scope = "guest") {
  const store = readScopedStore(ACCOUNT_ADDRESSES_KEY);
  const current = Array.isArray(store[scope]) ? store[scope] : [];
  const next = current.map((item) => ({
    ...item,
    isDefault: item.id === addressId,
  }));
  store[scope] = next;
  writeScopedStore(ACCOUNT_ADDRESSES_KEY, store);
  return next;
}

function deleteAddress(addressId, scope = "guest") {
  const store = readScopedStore(ACCOUNT_ADDRESSES_KEY);
  const current = Array.isArray(store[scope]) ? store[scope] : [];
  const filtered = current.filter((item) => item.id !== addressId);
  if (filtered.length > 0 && !filtered.some((item) => item.isDefault)) {
    filtered[0] = { ...filtered[0], isDefault: true };
  }
  store[scope] = filtered;
  writeScopedStore(ACCOUNT_ADDRESSES_KEY, store);
  return filtered;
}

function loadAccountPreferences(scope = "guest") {
  const store = readScopedStore(ACCOUNT_PREFS_KEY);
  const saved = store[scope];
  return {
    notes: Array.isArray(saved?.notes) ? saved.notes : [],
    deliveryOption:
      saved?.deliveryOption === "pickup" ? "pickup" : "delivery",
  };
}

function saveAccountPreferences(prefs, scope = "guest") {
  const store = readScopedStore(ACCOUNT_PREFS_KEY);
  const next = {
    notes: Array.isArray(prefs?.notes) ? prefs.notes : [],
    deliveryOption:
      prefs?.deliveryOption === "pickup" ? "pickup" : "delivery",
  };
  store[scope] = next;
  writeScopedStore(ACCOUNT_PREFS_KEY, store);
  return next;
}

function escapeAccountHTML(value) {
  return String(value ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

if (typeof document !== "undefined") {
  document.addEventListener("DOMContentLoaded", () => {
    const shop = typeof window !== "undefined" ? window.BlissShopper : null;
    const $ = (id) => document.getElementById(id);

    const tabs = Array.from(document.querySelectorAll("[data-account-tab]"));
    const panels = {
      profile: $("panel-profile"),
      orders: $("panel-orders"),
      addresses: $("panel-addresses"),
      preferences: $("panel-preferences"),
    };

    function activateTab(tabName) {
      tabs.forEach((btn) => {
        const active = btn.dataset.accountTab === tabName;
        btn.classList.toggle("is-active", active);
        btn.setAttribute("aria-selected", active ? "true" : "false");
      });
      Object.entries(panels).forEach(([key, panel]) => {
        if (panel) {
          panel.hidden = key !== tabName;
        }
      });
    }

    tabs.forEach((btn) => {
      btn.addEventListener("click", () => {
        activateTab(btn.dataset.accountTab);
      });
    });

    function currentScope() {
      return getAccountStorageScope(shop ? shop.user : null);
    }

    function renderProfile() {
      const user = shop ? shop.user : null;
      const signInBtn = $("accountSignInBtn");
      const guestCallout = $("accountGuestCallout");
      const profileCard = $("accountProfileCard");
      if (signInBtn) signInBtn.hidden = Boolean(user);
      if (guestCallout) guestCallout.hidden = Boolean(user);
      if (profileCard) profileCard.hidden = !user;

      if (!user) return;
      if ($("accountDisplayName")) {
        $("accountDisplayName").textContent = user.name || "Shopper";
      }
      if ($("accountEmail")) {
        $("accountEmail").textContent = user.email || "";
      }
      if ($("accountMeta")) {
        const joined = user.created_at
          ? `Member since ${new Date(user.created_at).toLocaleDateString("en-KE", { year: "numeric", month: "short", day: "numeric" })}`
          : "Verified customer";
        $("accountMeta").textContent = joined;
      }
      if ($("profileNameInput")) {
        $("profileNameInput").value = user.name || "";
      }
      const avatar = $("accountAvatar");
      if (avatar) {
        avatar.hidden = true;
        if (user.picture_url) {
          try {
            const url = new URL(user.picture_url);
            if (url.protocol === "https:") {
              avatar.src = url.href;
              avatar.hidden = false;
            }
          } catch {}
        }
      }
    }

    function renderAddresses() {
      const listEl = $("addressList");
      const emptyEl = $("addressEmpty");
      if (!listEl || !emptyEl) return;
      const addresses = loadSavedAddresses(currentScope());
      if (addresses.length === 0) {
        listEl.innerHTML = "";
        emptyEl.hidden = false;
        return;
      }
      emptyEl.hidden = true;
      listEl.innerHTML = addresses
        .map(
          (addr) => `
        <article class="account-address-card" data-address-id="${escapeAccountHTML(addr.id)}">
          <div class="account-address-head">
            <strong>${escapeAccountHTML(addr.label)}</strong>
            ${addr.isDefault ? '<span class="account-badge">Default</span>' : ""}
          </div>
          <p>${escapeAccountHTML(addr.recipient)} · ${escapeAccountHTML(addr.phone)}</p>
          <p>${escapeAccountHTML(addr.area)}</p>
          ${addr.notes ? `<p class="account-address-notes">${escapeAccountHTML(addr.notes)}</p>` : ""}
          <div class="account-address-actions">
            ${
              addr.isDefault
                ? ""
                : `<button type="button" class="account-secondary-btn" data-set-default="${escapeAccountHTML(addr.id)}">Set default</button>`
            }
            <button type="button" class="account-secondary-btn" data-delete-address="${escapeAccountHTML(addr.id)}">Delete</button>
          </div>
        </article>
      `,
        )
        .join("");

      listEl.querySelectorAll("[data-set-default]").forEach((btn) => {
        btn.addEventListener("click", () => {
          try {
            setDefaultAddress(btn.dataset.setDefault, currentScope());
            renderAddresses();
          } catch (error) {
            if ($("addressStatus")) {
              $("addressStatus").textContent =
                error.message || "Could not update default address.";
            }
          }
        });
      });
      listEl.querySelectorAll("[data-delete-address]").forEach((btn) => {
        btn.addEventListener("click", () => {
          try {
            deleteAddress(btn.dataset.deleteAddress, currentScope());
            renderAddresses();
          } catch (error) {
            if ($("addressStatus")) {
              $("addressStatus").textContent =
                error.message || "Could not delete address.";
            }
          }
        });
      });
    }

    function renderPreferences() {
      const prefs = loadAccountPreferences(currentScope());
      const form = $("preferencesForm");
      if (!form) return;
      form.querySelectorAll('input[name="notes"]').forEach((input) => {
        input.checked = prefs.notes.includes(input.value);
      });
      if ($("prefDeliveryOption")) {
        $("prefDeliveryOption").value = prefs.deliveryOption;
      }
    }

    async function renderOrders() {
      const listEl = $("accountOrdersList");
      const emptyEl = $("accountOrdersEmpty");
      const statusEl = $("accountOrdersStatus");
      const activeBanner = $("activeOrderBanner");
      const activeLink = $("activeOrderLink");
      if (!listEl || !emptyEl || !statusEl) return;

      const active = shop ? shop.read("bliss_active_order") : null;
      if (activeBanner && activeLink) {
        if (active && active.id) {
          activeBanner.hidden = false;
          activeLink.href = `/order/${encodeURIComponent(active.id)}`;
        } else {
          activeBanner.hidden = true;
        }
      }

      if (!shop || !shop.user) {
        listEl.innerHTML = "";
        emptyEl.hidden = false;
        statusEl.textContent = "Sign in to view your verified order history.";
        return;
      }

      statusEl.textContent = "Loading your orders...";
      try {
        const data = await shop.request("/account/orders");
        const orders = Array.isArray(data.orders) ? data.orders : [];
        statusEl.textContent = "";
        if (orders.length === 0) {
          listEl.innerHTML = "";
          emptyEl.hidden = false;
          return;
        }
        emptyEl.hidden = true;
        listEl.innerHTML = orders
          .map((ord) => {
            const created = ord.created_at
              ? new Date(ord.created_at).toLocaleDateString("en-KE", {
                  year: "numeric",
                  month: "short",
                  day: "numeric",
                })
              : "";
            const itemCount = Array.isArray(ord.items)
              ? ord.items.reduce((sum, it) => sum + (it.quantity || 0), 0)
              : 0;
            return `
            <article class="account-order-card">
              <div class="account-order-head">
                <div>
                  <strong>Order ${escapeAccountHTML(ord.id)}</strong>
                  <p class="account-card-meta">${escapeAccountHTML(created)} · ${itemCount} item(s)</p>
                </div>
                <span class="account-badge">${escapeAccountHTML(ord.payment_status || "PENDING")}</span>
              </div>
              <div class="account-order-foot">
                <span>KES ${Number(ord.total_kes || 0).toLocaleString("en-KE")} · ${escapeAccountHTML(ord.fulfillment_status || "unfulfilled")}</span>
                <a href="/order/${encodeURIComponent(ord.id)}" class="account-secondary-btn">View Order</a>
              </div>
            </article>
          `;
          })
          .join("");
      } catch (error) {
        statusEl.textContent = error.message || "Unable to load orders.";
      }
    }

    const profileForm = $("profileForm");
    if (profileForm) {
      profileForm.addEventListener("submit", async (event) => {
        event.preventDefault();
        if (!shop || !shop.user) return;
        const statusEl = $("profileStatus");
        const name = $("profileNameInput")?.value?.trim() || "";
        if (!name) return;
        if (statusEl) statusEl.textContent = "Saving...";
        try {
          const data = await shop.request("/account/profile", {
            method: "PATCH",
            body: JSON.stringify({ name }),
          });
          if (data.user && $("accountDisplayName")) {
            $("accountDisplayName").textContent = data.user.name;
          }
          if (statusEl) statusEl.textContent = "Profile updated.";
        } catch (error) {
          if (statusEl) {
            statusEl.textContent = error.message || "Could not update profile.";
          }
        }
      });
    }

    const addressForm = $("addressForm");
    if (addressForm) {
      addressForm.addEventListener("submit", (event) => {
        event.preventDefault();
        const statusEl = $("addressStatus");
        try {
          saveAddress(
            {
              label: $("addrLabel")?.value,
              recipient: $("addrRecipient")?.value,
              phone: $("addrPhone")?.value,
              area: $("addrArea")?.value,
              notes: $("addrNotes")?.value,
              isDefault: $("addrDefault")?.checked,
            },
            currentScope(),
          );
          addressForm.reset();
          if (statusEl) {
            statusEl.textContent = "Address saved.";
          }
          renderAddresses();
        } catch (error) {
          if (statusEl) {
            statusEl.textContent =
              error.message || "Could not save address on this device.";
          }
        }
      });
    }

    const prefsForm = $("preferencesForm");
    if (prefsForm) {
      prefsForm.addEventListener("submit", (event) => {
        event.preventDefault();
        const statusEl = $("preferencesStatus");
        const notes = Array.from(
          prefsForm.querySelectorAll('input[name="notes"]:checked'),
        ).map((el) => el.value);
        try {
          saveAccountPreferences(
            {
              notes,
              deliveryOption: $("prefDeliveryOption")?.value,
            },
            currentScope(),
          );
          if (statusEl) {
            statusEl.textContent = "Preferences saved.";
          }
        } catch (error) {
          if (statusEl) {
            statusEl.textContent =
              error.message || "Could not save preferences on this device.";
          }
        }
      });
    }

    $("refreshOrdersBtn")?.addEventListener("click", renderOrders);
    $("accountLogoutBtn")?.addEventListener("click", () => {
      $("shopperLogout")?.click();
    });
    $("accountRevokeAllBtn")?.addEventListener("click", async () => {
      if (!shop) return;
      try {
        await shop.request("/auth/revoke-all", { method: "POST", body: "{}" });
        window.location.reload();
      } catch (error) {
        if ($("profileStatus")) {
          $("profileStatus").textContent =
            error.message || "Failed to revoke sessions.";
        }
      }
    });

    function syncAll() {
      renderProfile();
      renderAddresses();
      renderPreferences();
      renderOrders();
    }

    if (shop && shop.ready) {
      shop.ready.then(syncAll);
    } else {
      syncAll();
    }

    if (typeof window !== "undefined") {
      window.addEventListener("bliss:identity", syncAll);
    }
  });
}
