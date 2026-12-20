package cdp

// MainWorldPermissionBridgeScript runs in the page's main world (with a customEvent bridge caught by the isolated world)
// so web pages requesting Notifications, Geolocation, Camera/Microphone, Clipboard, or showPicker() trigger Vantaloom's native overlays!
const MainWorldPermissionBridgeScript = `(function() {
  if (window.__vtlPermHooked) return;
  window.__vtlPermHooked = true;
  let reqSeq = 0;
  const pending = new Map();

  window.addEventListener("__vtl_perm_res__", (ev) => {
    const d = ev.detail || {};
    const cb = pending.get(d.token);
    if (cb) {
      pending.delete(d.token);
      cb(Boolean(d.accept));
    }
  });

  function askPermission(permission) {
    return new Promise((resolve) => {
      const token = "perm-" + (++reqSeq) + "-" + Math.random().toString(36).slice(2, 7);
      pending.set(token, resolve);
      window.dispatchEvent(new CustomEvent("__vtl_perm_req__", {
        detail: { token, permission }
      }));
    });
  }

  if (typeof Notification !== "undefined" && Notification.requestPermission) {
    const origReq = Notification.requestPermission.bind(Notification);
    Notification.requestPermission = function(cb) {
      if (Notification.permission === "granted" || Notification.permission === "denied") {
        return origReq(cb);
      }
      return askPermission("notifications").then((ok) => {
        const res = ok ? "granted" : "denied";
        if (typeof cb === "function") cb(res);
        return res;
      });
    };
  }

  if (navigator.geolocation && navigator.geolocation.getCurrentPosition) {
    const origGeo = navigator.geolocation.getCurrentPosition.bind(navigator.geolocation);
    navigator.geolocation.getCurrentPosition = function(success, error, opts) {
      askPermission("geolocation").then((ok) => {
        if (!ok) {
          if (typeof error === "function") error({ code: 1, message: "User denied Geolocation", PERMISSION_DENIED: 1 });
          return;
        }
        origGeo(success, error, opts);
      });
    };
  }

  if (navigator.mediaDevices && navigator.mediaDevices.getUserMedia) {
    const origMedia = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
    navigator.mediaDevices.getUserMedia = function(constraints) {
      const kind = constraints && constraints.video ? "camera" : "microphone";
      return askPermission(kind).then((ok) => {
        if (!ok) throw new DOMException("Permission denied", "NotAllowedError");
        return origMedia(constraints);
      });
    };
  }

  const PICKER_TYPES = new Set(["date", "time", "datetime-local", "month", "week", "color"]);
  if (typeof HTMLInputElement !== "undefined" && HTMLInputElement.prototype) {
    const origInputShow = HTMLInputElement.prototype.showPicker;
    HTMLInputElement.prototype.showPicker = function() {
      const t = (this.getAttribute("type") || this.type || "").toLowerCase();
      if (PICKER_TYPES.has(t)) {
        if (this.disabled || (t !== "color" && this.readOnly)) return;
        this.dispatchEvent(new CustomEvent("__vtl_picker_open__", { bubbles: true, composed: true }));
        return;
      }
      if (typeof origInputShow === "function") return origInputShow.call(this);
    };
  }
  if (typeof HTMLSelectElement !== "undefined" && HTMLSelectElement.prototype) {
    HTMLSelectElement.prototype.showPicker = function() {
      if (this.disabled) return;
      this.dispatchEvent(new CustomEvent("__vtl_picker_open__", { bubbles: true, composed: true }));
    };
  }
})();`

// IsolatedPermissionRelayScript listens for `__vtl_perm_req__` on the shared DOM `window` from the isolated world
// and relays only `{token, permission}` over `__vtlEmit` (never trusting Main-World origin payloads),
// while exposing `__vtlResolvePerm(token, accept)`.
const IsolatedPermissionRelayScript = `(function() {
  if (window.__vtlPermRelayInstalled) return;
  window.__vtlPermRelayInstalled = true;
  window.addEventListener("__vtl_perm_req__", (ev) => {
    try {
      const d = ev.detail || {};
      if (typeof d.token === "string" && d.token && typeof d.permission === "string" && d.permission && typeof window.__vtlEmit === "function") {
        window.__vtlEmit(JSON.stringify({
          type: "permission-popup",
          token: d.token,
          permission: d.permission
        }));
      }
    } catch (_) {}
  });
  window.__vtlResolvePerm = function(token, accept) {
    window.dispatchEvent(new CustomEvent("__vtl_perm_res__", { detail: { token, accept: Boolean(accept) } }));
    return true;
  };
})();`
