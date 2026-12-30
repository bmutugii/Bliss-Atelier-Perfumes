(() => {
  if (/^\/(admin(?:\/|$)|dashboard)/.test(location.pathname)) return;
  const $ = (id) => document.getElementById(id);
  const getAccountMenu = () => $("accountMenu");
  document.addEventListener("click", (event) => {
    const menu = getAccountMenu();
    if (menu?.open && !menu.contains(event.target)) menu.open = false;
  });
  document.addEventListener("keydown", (event) => {
    const menu = getAccountMenu();
    if (event.key === "Escape" && menu?.open) {
      event.preventDefault();
      menu.open = false;
      menu.querySelector("summary")?.focus?.();
    }
  });
  const SIGNIN_PROMPT_KEY = "bliss_signin_prompt_dismissed_at";
  const SIGNIN_PROMPT_COOLDOWN_MS = 3 * 24 * 60 * 60 * 1000;
  let user = null,
    csrf = "",
    offset = 0;
  function safeReturnPath(pathname, search) {
    const candidate = String(pathname || "/") + String(search || "");
    if (!candidate.startsWith("/") || candidate.startsWith("//")) return "/";
    return candidate;
  }
  function shouldShowSignInPrompt(currentUser, pathname, nowMs = Date.now()) {
    if (currentUser) return false;
    if (/^\/(admin(?:\/|$)|dashboard)/.test(pathname || "")) return false;
    try {
      const raw = localStorage.getItem(SIGNIN_PROMPT_KEY);
      const dismissedAt = Number(raw);
      if (
        Number.isFinite(dismissedAt) &&
        dismissedAt > 0 &&
        nowMs - dismissedAt < SIGNIN_PROMPT_COOLDOWN_MS
      ) {
        return false;
      }
    } catch {}
    return true;
  }
  function dismissSignInPrompt(nowMs = Date.now()) {
    try {
      localStorage.setItem(SIGNIN_PROMPT_KEY, String(nowMs));
    } catch {}
    const prompt = $("googleSignInPrompt");
    if (prompt) prompt.hidden = true;
  }
  function syncSignInPrompt() {
    const prompt = $("googleSignInPrompt");
    if (!prompt) return;
    if (!shouldShowSignInPrompt(user, location.pathname, Date.now())) {
      prompt.hidden = true;
      return;
    }
    const link = $("googleSignInPromptLink");
    if (link) {
      const returnPath = safeReturnPath(location.pathname, location.search);
      link.href =
        "/api/auth/google?return_url=" + encodeURIComponent(returnPath);
    }
    prompt.hidden = false;
  }
  function profile() {
    if (!$("shopperSignIn")) return;
    $("shopperSignIn").hidden = !!user;
    $("shopperName").hidden = !user;
    $("shopperName").textContent = user?.name || "";
    $("shopperLogout").hidden = !user;
    if ($("shopperDeactivate")) $("shopperDeactivate").hidden = !user;
    const isAuthorizedStaff = Boolean(
      user &&
      (user.role === "owner" || user.role === "employee") &&
      user.is_active !== false,
    );
    document.querySelectorAll("[data-staff-only]").forEach((el) => {
      el.hidden = !isAuthorizedStaff;
    });
    const image = $("shopperAvatar");
    image.hidden = true;
    if (user?.picture_url) {
      try {
        const url = new URL(user.picture_url);
        if (url.protocol === "https:") {
          image.src = url.href;
          image.hidden = false;
        }
      } catch {}
    }
    const active = read("bliss_active_order");
    $("resumeOrder").hidden = !active?.id;
    if (active?.id)
      $("resumeOrder").href = "/order/" + encodeURIComponent(active.id);
  }
  function read(key) {
    try {
      return JSON.parse(localStorage.getItem(key) || "null");
    } catch {
      return null;
    }
  }
  function write(key, value) {
    try {
      localStorage.setItem(key, JSON.stringify(value));
    } catch {
      throw new Error(
        "Browser storage is unavailable. Enable site storage before placing an order.",
      );
    }
  }
  async function request(path, options = {}) {
    if (window.BlissConnection.offline)
      throw new Error("Connection paused. Your inputs are preserved.");
    const headers = { ...options.headers };
    if (options.method && options.method !== "GET") {
      headers["Content-Type"] = "application/json";
      if (csrf) headers["X-CSRF-Token"] = csrf;
    }
    let response;
    try {
      response = await fetch("/api" + path, {
        ...options,
        headers,
        credentials: "same-origin",
        cache: "no-store",
        signal: AbortSignal.timeout(15000),
      });
    } catch (error) {
      window.BlissConnection.dropped();
      throw new Error(
        "Connection interrupted. Check this order before trying again.",
      );
    }
    const date = Date.parse(response.headers.get("Date") || "");
    if (Number.isFinite(date)) offset = date - Date.now();
    if (response.status >= 500) {
      window.BlissConnection.dropped();
      throw new Error(
        "The atelier is temporarily unavailable. Your inputs are preserved.",
      );
    }
    let data;
    try {
      data = await response.json();
    } catch {
      throw new Error(
        "The atelier returned an unreadable response. Please check your order before retrying.",
      );
    }
    if (!response.ok) {
      if (response.status === 401) {
        user = null;
        csrf = "";
        profile();
      }
      const error = new Error(
        response.status === 401
          ? "Sign in again or open this order in the browser where you placed it."
          : response.status === 403
            ? "You do not have access to this order or your session changed. Please sign in again."
            : data.error || "Could not complete this request.",
      );
      error.status = response.status;
      error.code = data.code;
      if (response.status === 429) {
        const delay = Number(response.headers.get("Retry-After"));
        error.retryAfter =
          Number.isFinite(delay) && delay > 0 ? delay * 1000 : 60000;
      }
      throw error;
    }
    return data;
  }
  async function auth() {
    try {
      const data = await request("/auth/me");
      user = data.user;
      csrf = data.csrf_token || "";
      $("shopperAuthMessage").textContent = "";
    } catch (error) {
      if (!error.status || error.status !== 401)
        $("shopperAuthMessage").textContent = error.message;
    }
    profile();
    syncSignInPrompt();
    window.dispatchEvent(new Event("bliss:identity"));
  }
  $("googleSignInPromptClose")?.addEventListener("click", () => {
    dismissSignInPrompt();
  });
  $("googleSignInPromptLater")?.addEventListener("click", () => {
    dismissSignInPrompt();
  });
  const ready = auth();
  $("shopperLogout")?.addEventListener("click", async () => {
    try {
      await request("/auth/logout", { method: "POST", body: "{}" });
      user = null;
      csrf = "";
      profile();
      if (accountMenu) accountMenu.open = false;
      window.dispatchEvent(new Event("bliss:identity"));
    } catch (error) {
      $("shopperAuthMessage").textContent = error.message;
    }
  });
  let deactStep = 1;
  function resetDeactModal() {
    deactStep = 1;
    if ($("deactivateModal")) $("deactivateModal").hidden = true;
    if ($("deactivateModalStep1")) $("deactivateModalStep1").hidden = false;
    if ($("deactivateModalStep2")) $("deactivateModalStep2").hidden = true;
    if ($("deactivateModalError")) {
      $("deactivateModalError").hidden = true;
      $("deactivateModalError").textContent = "";
    }
    if ($("deactivateModalConfirm")) {
      $("deactivateModalConfirm").disabled = false;
      $("deactivateModalConfirm").textContent = "Deactivate";
    }
  }
  $("shopperDeactivate")?.addEventListener("click", () => {
    if (accountMenu) accountMenu.open = false;
    resetDeactModal();
    if ($("deactivateModal")) $("deactivateModal").hidden = false;
  });
  $("deactivateModalCancel")?.addEventListener("click", () => {
    resetDeactModal();
  });
  $("deactivateModalConfirm")?.addEventListener("click", async () => {
    if (deactStep === 1) {
      deactStep = 2;
      if ($("deactivateModalStep1")) $("deactivateModalStep1").hidden = true;
      if ($("deactivateModalStep2")) $("deactivateModalStep2").hidden = false;
      if ($("deactivateModalConfirm"))
        $("deactivateModalConfirm").textContent = "Confirm Deactivation";
      return;
    }
    try {
      if ($("deactivateModalConfirm")) {
        $("deactivateModalConfirm").disabled = true;
        $("deactivateModalConfirm").textContent = "Deactivating...";
      }
      await request("/auth/deactivate", { method: "POST", body: "{}" });
      resetDeactModal();
      user = null;
      csrf = "";
      try {
        localStorage.removeItem("bliss_active_order");
      } catch {}
      if ($("shopperAuthMessage"))
        $("shopperAuthMessage").textContent =
          "Account deactivated. All active sessions have ended.";
      profile();
      window.dispatchEvent(new Event("bliss:identity"));
    } catch (error) {
      if ($("deactivateModalError")) {
        $("deactivateModalError").hidden = false;
        $("deactivateModalError").textContent = error.message;
      }
      if ($("deactivateModalConfirm")) {
        $("deactivateModalConfirm").disabled = false;
        $("deactivateModalConfirm").textContent = "Confirm Deactivation";
      }
    }
  });
  window.addEventListener("bliss:connection", () => {
    if (!window.BlissConnection.offline) auth();
  });
  window.addEventListener("storage", profile);
  window.BlissShopper = {
    request,
    read,
    write,
    ready,
    profile,
    shouldShowSignInPrompt,
    dismissSignInPrompt,
    get user() {
      return user;
    },
    get now() {
      return Date.now() + offset;
    },
    uuid: () => crypto.randomUUID(),
  };
})();
