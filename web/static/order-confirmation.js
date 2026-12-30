function resolveOrderIdFromLocation(pathname, search, activeOrder) {
  const pathMatch = /^\/order\/([^/]+)\/(?:confirmation|track)\/?$/.exec(
    pathname || "",
  );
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

function escapeOrderFlowHTML(value) {
  return String(value ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function formatOrderMoney(value) {
  return "KES " + Number(value || 0).toLocaleString("en-KE");
}

function extractOrderReceipt(order, payStatus) {
  return (
    (payStatus && (payStatus.receiptNumber || payStatus.MpesaReceiptNumber)) ||
    (payStatus &&
      payStatus.latestAttempt &&
      (payStatus.latestAttempt.providerReferenceId ||
        payStatus.latestAttempt.providerTransactionId)) ||
    (order &&
      order.latest_attempt &&
      (order.latest_attempt.providerReferenceId ||
        order.latest_attempt.providerTransactionId)) ||
    ""
  );
}

function computeConfirmationTotals(order) {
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
  const grandTotal =
    breakdown && Number.isFinite(breakdown.payable_merchant_kes)
      ? breakdown.payable_merchant_kes +
        (Number.isFinite(breakdown.customer_direct_kes)
          ? breakdown.customer_direct_kes
          : 0)
      : itemsSubtotal + deliveryFee;
  return { itemsSubtotal, deliveryFee, grandTotal };
}

if (typeof document !== "undefined") {
  document.addEventListener("DOMContentLoaded", () => {
    const shop = typeof window !== "undefined" ? window.BlissShopper : null;
    const $ = (id) => document.getElementById(id);

    async function loadConfirmation() {
      const statusEl = $("confirmationStatus");
      const missingEl = $("confirmationMissing");
      const contentEl = $("confirmationContent");
      if (!statusEl || !missingEl || !contentEl) return;

      const active = shop ? shop.read("bliss_active_order") : null;
      const orderId = resolveOrderIdFromLocation(
        window.location.pathname,
        window.location.search,
        active,
      );

      if (!orderId) {
        statusEl.textContent = "";
        contentEl.hidden = true;
        missingEl.hidden = false;
        return;
      }

      statusEl.textContent = "Loading your order confirmation...";
      missingEl.hidden = true;
      let guestToken =
        active && active.id === orderId && active.token ? active.token : "";
      if (!guestToken) {
        try {
          guestToken =
            sessionStorage.getItem("bliss_order_token_" + orderId) || "";
        } catch {}
      }
      const headers = guestToken ? { "X-Guest-Token": guestToken } : {};

      try {
        const orderRes = await shop.request(
          "/orders/" + encodeURIComponent(orderId),
          { headers },
        );
        const order = orderRes.order || orderRes;
        let payStatus = null;
        try {
          payStatus = await shop.request(
            "/orders/" + encodeURIComponent(orderId) + "/payment-status",
            { headers },
          );
        } catch {}

        const paymentState =
          (payStatus && payStatus.paymentStatus) ||
          order.payment_status ||
          order.paymentStatus ||
          "PENDING";
        const isPaid = paymentState === "PAID";

        if ($("confirmationHeading")) {
          $("confirmationHeading").textContent = isPaid
            ? "Thank You — Order Confirmed"
            : "Order Saved";
        }
        if ($("confirmationLead")) {
          $("confirmationLead").textContent = isPaid
            ? "Your M-Pesa payment has been verified and the Mombasa Atelier is preparing your fragrances."
            : "Your order is recorded. Complete delivery quote approval or M-Pesa payment to finalize dispatch.";
        }
        if ($("confirmOrderId")) {
          $("confirmOrderId").textContent = order.id || orderId;
        }
        if ($("confirmOrderDate")) {
          $("confirmOrderDate").textContent = order.created_at
            ? "Placed on " +
              new Date(order.created_at).toLocaleString("en-KE", {
                year: "numeric",
                month: "short",
                day: "numeric",
                hour: "2-digit",
                minute: "2-digit",
              })
            : "";
        }
        if ($("confirmPaymentBadge")) {
          $("confirmPaymentBadge").textContent = paymentState;
          $("confirmPaymentBadge").classList.toggle("is-paid", isPaid);
        }
        if ($("confirmFulfillment")) {
          $("confirmFulfillment").textContent =
            order.fulfillment_status || "unfulfilled";
        }
        if ($("confirmDeliveryOption")) {
          const opt = String(order.delivery_option || "").toLowerCase();
          $("confirmDeliveryOption").textContent =
            opt === "pickup" || opt === "showroom_pickup"
              ? "Mombasa Atelier Pickup (Free)"
              : "Courier Delivery";
        }
        if ($("confirmPaymentMethod")) {
          $("confirmPaymentMethod").textContent =
            order.payment_method || "M-Pesa";
        }

        const receipt = extractOrderReceipt(order, payStatus);
        if ($("confirmReceiptRow") && $("confirmReceipt")) {
          $("confirmReceiptRow").hidden = !receipt;
          $("confirmReceipt").textContent = receipt || "—";
        }

        if ($("confirmationTrackLink")) {
          $("confirmationTrackLink").href =
            "/order/" + encodeURIComponent(orderId) + "/track";
        }
        if ($("confirmDetailsLink")) {
          $("confirmDetailsLink").href =
            "/order/" + encodeURIComponent(orderId);
        }

        const items = Array.isArray(order.items) ? order.items : [];
        if ($("confirmItemsList")) {
          $("confirmItemsList").innerHTML = items.length
            ? items
                .map(
                  (it) => `
            <div class="order-item-row">
              <div>
                <strong>${escapeOrderFlowHTML(it.product_name || it.name || "Fragrance")}</strong>
                <p class="order-flow-meta">${escapeOrderFlowHTML(it.product_size || "")} × ${Number(it.quantity || 0)}</p>
              </div>
              <span>${formatOrderMoney(it.subtotal_kes || (it.unit_price_kes || 0) * (it.quantity || 0))}</span>
            </div>
          `,
                )
                .join("")
            : '<p class="order-flow-meta">No item breakdown available.</p>';
        }

        const { itemsSubtotal, deliveryFee, grandTotal } =
          computeConfirmationTotals(order);

        if ($("confirmItemsSubtotal")) {
          $("confirmItemsSubtotal").textContent =
            formatOrderMoney(itemsSubtotal);
        }
        if ($("confirmDeliveryFeeRow") && $("confirmDeliveryFee")) {
          $("confirmDeliveryFeeRow").hidden = deliveryFee <= 0;
          $("confirmDeliveryFee").textContent = formatOrderMoney(deliveryFee);
        }
        if ($("confirmGrandTotal")) {
          $("confirmGrandTotal").textContent = formatOrderMoney(grandTotal);
        }

        statusEl.textContent = "";
        contentEl.hidden = false;
      } catch (error) {
        statusEl.textContent = "";
        contentEl.hidden = true;
        missingEl.hidden = false;
        if ($("confirmationMissingCopy") && error && error.message) {
          $("confirmationMissingCopy").textContent = error.message;
        }
      }
    }

    if (shop && shop.ready) {
      shop.ready.then(loadConfirmation);
    } else {
      loadConfirmation();
    }
    if (typeof window !== "undefined") {
      window.addEventListener("bliss:identity", loadConfirmation);
    }
  });
}
