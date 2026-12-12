function moveToCart(id) {
  const product = typeof getProduct === "function" ? getProduct(id) : null;
  if (!product || !catalogFresh() || !product.available) {
    return false;
  }
  const prevQty = typeof cart === "object" && cart ? cart[id] || 0 : 0;
  addToCart(id);
  const nextQty = typeof cart === "object" && cart ? cart[id] || 0 : 0;
  if (nextQty <= prevQty) {
    return false;
  }
  removeFromWishlist(id);
  if (typeof updateCartBadges === "function") {
    updateCartBadges();
  }
  if (typeof updateWishlistBadges === "function") {
    updateWishlistBadges();
  }
  if (typeof syncWishlistButtons === "function") {
    syncWishlistButtons();
  }
  return true;
}

function renderWishlist() {
  const gridEl = document.getElementById("wishlistGrid");
  const emptyEl = document.getElementById("wishlistEmpty");
  const countEl = document.getElementById("wishlistCount");
  const clearBtn = document.getElementById("clearWishlistBtn");
  if (!gridEl || !emptyEl || !countEl || !clearBtn) {
    return;
  }

  const savedIds = typeof getWishlist === "function" ? getWishlist() : [];
  const savedProducts = savedIds
    .map((id) => (typeof getProduct === "function" ? getProduct(id) : null))
    .filter(Boolean);

  countEl.textContent = String(savedProducts.length);
  clearBtn.disabled = savedProducts.length === 0;

  if (savedProducts.length === 0) {
    gridEl.innerHTML = "";
    gridEl.hidden = true;
    emptyEl.hidden = false;
    return;
  }

  gridEl.hidden = false;
  emptyEl.hidden = true;

  const isFresh = typeof catalogFresh === "function" ? catalogFresh() : true;
  gridEl.innerHTML = savedProducts
    .map((p) => {
      const canBuy = isFresh && Boolean(p.available);
      const stockLabel = !isFresh
        ? "Refreshing stock"
        : p.available
          ? "In stock"
          : "Currently unavailable";
      const imgSrc = (p.images && p.images[0]) || p.image || "";
      const priceText =
        typeof formatKes === "function"
          ? formatKes(p.priceKes)
          : `KES ${p.priceKes}`;
      const productUrl = p.slug ? `/products/${p.slug}` : "/#collection";
      return `
        <article class="wishlist-card" data-wishlist-card="${p.id}">
          <a href="${productUrl}" class="wishlist-card-media">
            <img src="${imgSrc}" alt="${p.name}" loading="lazy" />
          </a>
          <div class="wishlist-card-body">
            <p class="wishlist-card-meta">${p.gender || "Unisex"} · ${p.category || "Fragrance"}</p>
            <h2 class="wishlist-card-name">
              <a href="${productUrl}">${p.name}</a>
            </h2>
            <p class="wishlist-card-notes">${p.notes || ""}</p>
            <div class="wishlist-card-row">
              <span class="wishlist-card-price">${priceText}</span>
              <span class="wishlist-card-stock ${canBuy ? "is-available" : "is-unavailable"}">${stockLabel}</span>
            </div>
            <div class="wishlist-card-actions">
              <button
                type="button"
                class="wishlist-move-btn"
                data-wishlist-move="${p.id}"
                ${canBuy ? "" : "disabled"}
              >
                Move to cart
              </button>
              <button
                type="button"
                class="wishlist-remove-btn"
                data-wishlist-remove="${p.id}"
              >
                Remove
              </button>
            </div>
          </div>
        </article>
      `;
    })
    .join("");

  gridEl.querySelectorAll("[data-wishlist-move]").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (moveToCart(btn.dataset.wishlistMove)) {
        renderWishlist();
      }
    });
  });

  gridEl.querySelectorAll("[data-wishlist-remove]").forEach((btn) => {
    btn.addEventListener("click", () => {
      removeFromWishlist(btn.dataset.wishlistRemove);
      renderWishlist();
    });
  });
}

if (typeof document !== "undefined") {
  document.addEventListener("DOMContentLoaded", () => {
    const clearBtn = document.getElementById("clearWishlistBtn");
    if (clearBtn) {
      clearBtn.addEventListener("click", () => {
        clearWishlist();
        renderWishlist();
      });
    }
    renderWishlist();
  });

  if (typeof document.addEventListener === "function") {
    document.addEventListener("wishlistUpdated", renderWishlist);
    document.addEventListener("catalogUpdated", renderWishlist);
  }
}
