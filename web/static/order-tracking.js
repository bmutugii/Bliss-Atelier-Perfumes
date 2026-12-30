function buildOrderTimeline(order, status) {
  const paymentState = String(
    (status && status.paymentStatus) ||
      (order && (order.payment_status || order.paymentStatus)) ||
      "PENDING",
  ).toUpperCase();
  const fulfillment = String(
    (order && (order.fulfillment_status || order.fulfillmentStatus)) ||
      "unfulfilled",
  ).toLowerCase();
  const deliveryOpt = String(
    (order && (order.delivery_option || order.deliveryOption)) || "delivery",
  ).toLowerCase();
  const isPickup =
    deliveryOpt === "pickup" || deliveryOpt === "showroom_pickup";
  const quote = order && order.delivery_quote ? order.delivery_quote : null;
  const quoteStatus = quote ? String(quote.status || "").toLowerCase() : "";
  const quoteAmount =
    quote && Number.isFinite(quote.amount_kes) ? quote.amount_kes : 0;
  const isPaid = paymentState === "PAID";
  const isExpired =
    Boolean(status && status.isExpired) || paymentState === "EXPIRED";

  let quoteStepState = "pending";
  let quoteStepNote = "Awaiting Mombasa Atelier courier quote.";
  if (isPickup) {
    quoteStepState = "done";
    quoteStepNote = "Free Mombasa Atelier showroom pickup selected.";
  } else if (quoteStatus === "accepted" || isPaid) {
    quoteStepState = "done";
    quoteStepNote =
      quoteAmount > 0
        ? `Courier quote accepted (KES ${Number(quoteAmount).toLocaleString("en-KE")}).`
        : "Delivery quote accepted.";
  } else if (quoteStatus === "pending" || quoteStatus === "offered") {
    quoteStepState = "active";
    quoteStepNote = `Quote ready (KES ${Number(quoteAmount).toLocaleString("en-KE")}) — awaiting your approval.`;
  } else if (quoteStatus === "rejected") {
    quoteStepState = "attention";
    quoteStepNote = "Quote declined — awaiting updated quote or pickup switch.";
  }

  let paymentStepState = "pending";
  let paymentStepNote = "Waiting for M-Pesa payment verification.";
  if (isPaid) {
    paymentStepState = "done";
    paymentStepNote = "M-Pesa payment verified.";
  } else if (paymentState === "FAILED" || isExpired) {
    paymentStepState = "attention";
    paymentStepNote = isExpired
      ? "Reservation hold expired before payment completed."
      : "Payment attempt did not complete. Retry from order details.";
  } else if (quoteStepState === "done") {
    paymentStepState = "active";
    paymentStepNote = "Ready for M-Pesa payment.";
  }

  let fulfillmentStepState = "pending";
  let fulfillmentStepNote = "Prepares after payment verification.";
  if (fulfillment === "fulfilled") {
    fulfillmentStepState = "done";
    fulfillmentStepNote = isPickup
      ? "Order collected / fulfilled at Mombasa Atelier."
      : "Order dispatched and fulfilled.";
  } else if (fulfillment === "cancelled") {
    fulfillmentStepState = "attention";
    fulfillmentStepNote = "Order cancelled.";
  } else if (isPaid) {
    fulfillmentStepState = "active";
    fulfillmentStepNote = isPickup
      ? "Preparing for Mombasa Atelier showroom pickup."
      : "Preparing bottles for courier dispatch.";
  }

  return [
    {
      key: "placed",
      title: "Order Placed",
      state: "done",
      note:
        order && order.created_at
          ? "Recorded on " +
            new Date(order.created_at).toLocaleDateString("en-KE", {
              year: "numeric",
              month: "short",
              day: "numeric",
            })
          : "Order recorded with stock reservation.",
    },
    {
      key: "quote",
      title: isPickup ? "Pickup Selected" : "Delivery Quote",
      state: quoteStepState,
      note: quoteStepNote,
    },
    {
      key: "payment",
      title: "Payment Verification",
      state: paymentStepState,
      note: paymentStepNote,
    },
    {
      key: "fulfillment",
      title: "Fulfillment & Handover",
      state: fulfillmentStepState,
      note: fulfillmentStepNote,
    },
  ];
}

function resolveTrackedOrderId(pathname, search, activeOrder) {
  const pathMatch = /^\/order\/([^/]+)\/track\/?$/.exec(pathname || "");
  if (pathMatch && pathMatch[1]) {
    try {
      return decodeURIComponent(pathMatch[1]).trim();
    } catch {
      return pathMatch[1].trim();
    }
  }
  try {
    const params = new URLSearchParams(search || "");
    const queryId = (params.get("id") || "").trim();
    if (queryId) return queryId;
  } catch {}
  if (activeOrder && activeOrder.id) {
    return String(activeOrder.id).trim();
  }
  return "";
}

function computeTrackingTotal(order) {
  const breakdown =
    order && order.payable_breakdown ? order.payable_breakdown : null;
  const quote = order && order.delivery_quote ? order.delivery_quote : null;
  const itemsSubtotal =
    breakdown && Number.isFinite(breakdown.items_subtotal_kes)
      ? breakdown.items_subtotal_kes
      : Number((order && (order.total_kes ?? order.totalKes)) || 0);
  const deliveryFee =
    breakdown && Number.isFinite(breakdown.transport_fee_kes)
      ? breakdown.transport_fee_kes
      : quote && Number.isFinite(quote.amount_kes)
        ? quote.amount_kes
        : 0;
  if (breakdown && Number.isFinite(breakdown.payable_merchant_kes)) {
    return (
      breakdown.payable_merchant_kes +
      (Number.isFinite(breakdown.customer_direct_kes)
        ? breakdown.customer_direct_kes
        : 0)
    );
  }
  return itemsSubtotal + deliveryFee;
}

function escapeTrackHTML(value) {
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
    let currentOrderId = "";

    async function fetchAndRenderOrder(orderId) {
      const statusEl = $("trackingStatus");
      const resultEl = $("trackingResult");
      if (!statusEl || !resultEl) return;
      const trimmed = String(orderId || "").trim();
      if (!trimmed) {
        resultEl.hidden = true;
        statusEl.textContent =
          "Enter an order reference ID to track its status.";
        return;
      }

      currentOrderId = trimmed;
      if ($("trackOrderInput")) $("trackOrderInput").value = trimmed;
      statusEl.textContent = "Checking live order status...";

      const active = shop ? shop.read("bliss_active_order") : null;
      let guestToken =
        active && active.id === trimmed && active.token ? active.token : "";
      if (!guestToken) {
        try {
          guestToken =
            sessionStorage.getItem("bliss_order_token_" + trimmed) || "";
        } catch {}
      }
      const headers = guestToken ? { "X-Guest-Token": guestToken } : {};

      try {
        const orderRes = await shop.request(
          "/orders/" + encodeURIComponent(trimmed),
          { headers },
        );
        const order = orderRes.order || orderRes;
        let payStatus = null;
        try {
          payStatus = await shop.request(
            "/orders/" + encodeURIComponent(trimmed) + "/payment-status",
            { headers },
          );
        } catch {}

        const steps = buildOrderTimeline(order, payStatus);
        if ($("trackOrderIdHeading")) {
          $("trackOrderIdHeading").textContent = order.id || trimmed;
        }
        if ($("trackOrderDate")) {
          $("trackOrderDate").textContent = order.created_at
            ? "Placed " +
              new Date(order.created_at).toLocaleString("en-KE", {
                year: "numeric",
                month: "short",
                day: "numeric",
                hour: "2-digit",
                minute: "2-digit",
              })
            : "";
        }
        if ($("trackingTimeline")) {
          $("trackingTimeline").innerHTML = steps
            .map(
              (step) => `
            <li class="order-timeline-step is-${escapeTrackHTML(step.state)}">
              <span class="order-timeline-dot" aria-hidden="true"></span>
              <div class="order-timeline-body">
                <strong>${escapeTrackHTML(step.title)}</strong>
                <p>${escapeTrackHTML(step.note)}</p>
              </div>
            </li>
          `,
            )
            .join("");
        }

        const items = Array.isArray(order.items) ? order.items : [];
        if ($("trackingItems")) {
          $("trackingItems").innerHTML = items.length
            ? items
                .map(
                  (it) => `
            <div class="order-item-row">
              <div>
                <strong>${escapeTrackHTML(it.product_name || it.name || "Fragrance")}</strong>
                <p class="order-flow-meta">${escapeTrackHTML(it.product_size || "")} × ${Number(it.quantity || 0)}</p>
              </div>
              <span>KES ${Number(it.subtotal_kes || (it.unit_price_kes || 0) * (it.quantity || 0)).toLocaleString("en-KE")}</span>
            </div>
          `,
                )
                .join("")
            : '<p class="order-flow-meta">No item details available.</p>';
        }

        const opt = String(order.delivery_option || "").toLowerCase();
        if ($("trackingDeliveryMode")) {
          $("trackingDeliveryMode").textContent =
            opt === "pickup" || opt === "showroom_pickup"
              ? "Mombasa Atelier Pickup"
              : "Courier Delivery";
        }
        const totalKes = computeTrackingTotal(order);
        if ($("trackingTotal")) {
          $("trackingTotal").textContent =
            "KES " + Number(totalKes).toLocaleString("en-KE");
        }
        if ($("trackManageLink")) {
          $("trackManageLink").href = "/order/" + encodeURIComponent(trimmed);
        }
        const isPaid =
          ((payStatus && payStatus.paymentStatus) ||
            order.payment_status ||
            "") === "PAID";
        if ($("trackConfirmLink")) {
          $("trackConfirmLink").href =
            "/order/" + encodeURIComponent(trimmed) + "/confirmation";
          $("trackConfirmLink").hidden = !isPaid;
        }

        statusEl.textContent = "";
        resultEl.hidden = false;
      } catch (error) {
        resultEl.hidden = true;
        statusEl.textContent =
          (error && error.message) ||
          "Could not load this order. Sign in or open from the browser used at checkout.";
      }
    }

    async function loadRecentOrders() {
      const wrap = $("trackRecentWrap");
      const list = $("trackRecentOrders");
      if (!wrap || !list) return;
      if (!shop || !shop.user) {
        wrap.hidden = true;
        list.innerHTML = "";
        return;
      }
      try {
        const data = await shop.request("/account/orders");
        const orders = Array.isArray(data.orders)
          ? data.orders.slice(0, 6)
          : [];
        if (orders.length === 0) {
          wrap.hidden = true;
          return;
        }
        wrap.hidden = false;
        list.innerHTML = orders
          .map(
            (ord) => `
          <button type="button" class="order-recent-chip" data-track-pick="${escapeTrackHTML(ord.id)}">
            ${escapeTrackHTML(ord.id)} · ${escapeTrackHTML(ord.payment_status || "PENDING")}
          </button>
        `,
          )
          .join("");
        list.querySelectorAll("[data-track-pick]").forEach((btn) => {
          btn.addEventListener("click", () => {
            fetchAndRenderOrder(btn.dataset.trackPick);
          });
        });
      } catch {
        wrap.hidden = true;
      }
    }

    const form = $("trackOrderForm");
    if (form) {
      form.addEventListener("submit", (event) => {
        event.preventDefault();
        fetchAndRenderOrder($("trackOrderInput")?.value || "");
      });
    }

    $("trackingRefreshBtn")?.addEventListener("click", () => {
      if (currentOrderId) {
        fetchAndRenderOrder(currentOrderId);
      }
    });

    function initTracking() {
      loadRecentOrders();
      const active = shop ? shop.read("bliss_active_order") : null;
      const initialId = resolveTrackedOrderId(
        window.location.pathname,
        window.location.search,
        active,
      );
      if (initialId) {
        fetchAndRenderOrder(initialId);
      }
    }

    if (shop && shop.ready) {
      shop.ready.then(initTracking);
    } else {
      initTracking();
    }
    if (typeof window !== "undefined") {
      window.addEventListener("bliss:identity", loadRecentOrders);
    }
  });
}
