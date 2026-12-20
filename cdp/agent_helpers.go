package cdp

// AgentHelperScript runs in the `vantaloom_ui` isolated world next to InjectedHelperScript and serves the agent's
// browser tools (never the page's own scripts):
//   - live-region watch around one action (`__vtlAgentLiveBegin` / `__vtlAgentLiveEnd`): toast / status / alert text that
//     appeared or changed because of the action;
//   - element helpers called with `this` = the element the agent referenced: hit test at a point (covered by what),
//     prepare a text replacement (focus + select all), read back a value, choose a native <select> option, list options,
//     scroll a scrollable container one step.
const AgentHelperScript = `(function() {
  if (window.__vtlAgentInstalled) return;
  window.__vtlAgentInstalled = true;

  const LIVE_SEL = '[aria-live]:not([aria-live="off"]),[role="alert"],[role="status"],[role="log"],[role="alertdialog"],output';
  const live = { obs: null, texts: [], seen: null };

  function squash(s) {
    return String(s || "").replace(/\s+/g, " ").trim();
  }

  function liveRootOf(node) {
    let el = node && (node.nodeType === 1 ? node : node.parentElement);
    while (el) {
      if (el.matches && el.matches(LIVE_SEL)) return el;
      el = el.parentElement;
    }
    return null;
  }

  function noteLive(root) {
    if (!root) return;
    const txt = squash(root.innerText || root.textContent);
    if (txt && !live.seen.has(txt)) {
      live.seen.add(txt);
      live.texts.push(txt.slice(0, 240));
    }
  }

  window.__vtlAgentLiveBegin = function() {
    try {
      if (live.obs) live.obs.disconnect();
      live.texts = [];
      live.seen = new Set();
      live.obs = new MutationObserver((muts) => {
        for (const m of muts) {
          noteLive(liveRootOf(m.target));
          if (m.type === "childList") {
            for (const n of m.addedNodes) {
              if (n.nodeType !== 1) continue;
              noteLive(liveRootOf(n));
              if (n.querySelectorAll) {
                for (const inner of n.querySelectorAll(LIVE_SEL)) noteLive(inner);
              }
            }
          }
        }
      });
      live.obs.observe(document.documentElement, {
        subtree: true,
        childList: true,
        characterData: true,
        attributes: true,
        attributeFilter: ["hidden", "class", "style", "aria-hidden", "open"]
      });
    } catch (_) {}
    return true;
  };

  window.__vtlAgentLiveEnd = function() {
    const out = live.texts.slice(0, 6);
    if (live.obs) live.obs.disconnect();
    live.obs = null;
    live.texts = [];
    return out;
  };

  function describe(el) {
    if (!el) return "nothing";
    const tag = (el.tagName || "").toLowerCase();
    const role = el.getAttribute && el.getAttribute("role");
    let name = "";
    try {
      name = squash(el.getAttribute("aria-label") || el.getAttribute("title") || el.innerText || el.value || "").slice(0, 60);
    } catch (_) {}
    let out = tag;
    if (el.id) out += "#" + el.id;
    if (role) out += "[role=" + role + "]";
    if (name) out += ' "' + name + '"';
    return out;
  }

  function composedContains(outer, inner) {
    let n = inner;
    while (n) {
      if (n === outer) return true;
      n = n.parentNode || (n.host ? n.host : null);
    }
    return false;
  }

  window.__vtlAgentHit = function(el, x, y) {
    let lx = x, ly = y;
    if (window !== window.top) {
      const r = el.getBoundingClientRect();
      if (r.width < 1 || r.height < 1) {
        return { ok: false, covered: "nothing (zero-size inside frame)" };
      }
      lx = r.left + r.width / 2;
      ly = r.top + r.height / 2;
      try {
        if (window.frameElement && window.top && window.top.document) {
          const topHit = window.top.document.elementFromPoint(x, y);
          if (topHit && topHit !== window.frameElement && !window.frameElement.contains(topHit)) {
            return { ok: false, covered: describe(topHit) };
          }
        }
      } catch (_) {}
    }
    let hit = document.elementFromPoint(lx, ly);
    while (hit && hit.shadowRoot) {
      const deeper = hit.shadowRoot.elementFromPoint(lx, ly);
      if (!deeper || deeper === hit) break;
      hit = deeper;
    }
    if (!hit) return { ok: false, covered: "nothing (point is outside the page)" };
    if (composedContains(el, hit) || composedContains(hit, el)) return { ok: true };
    // A <label> for the element (or a label wrapping it) forwards the click: fine.
    const lab = hit.closest ? hit.closest("label") : null;
    if (lab && (lab.control === el || lab.contains(el))) return { ok: true };
    return { ok: false, covered: describe(hit) };
  };

  window.__vtlAgentKind = function(el) {
    if (!el || el.nodeType !== 1) return "other";
    if (el.isContentEditable) return "editable";
    const tag = el.tagName;
    if (tag === "SELECT") return "select";
    if (tag === "TEXTAREA") return "textarea";
    if (tag === "INPUT") {
      const t = (el.type || "text").toLowerCase();
      if (["checkbox", "radio", "button", "submit", "reset", "image", "file", "range", "color", "hidden"].includes(t)) return "input-" + t;
      return "input";
    }
    return "other";
  };

  window.__vtlAgentPrepareText = function(el) {
    const kind = window.__vtlAgentKind(el);
    if (kind !== "input" && kind !== "textarea" && kind !== "editable") {
      return { ok: false, kind: kind };
    }
    if (el.disabled) return { ok: false, kind: kind, reason: "disabled" };
    if (el.readOnly) return { ok: false, kind: kind, reason: "readonly" };
    try { el.scrollIntoView({ block: "center", inline: "nearest" }); } catch (_) {}
    el.focus();
    if (kind === "editable") {
      const r = document.createRange();
      r.selectNodeContents(el);
      const s = window.getSelection();
      s.removeAllRanges();
      s.addRange(r);
    } else if (typeof el.select === "function") {
      el.select();
    }
    const active = document.activeElement;
    return { ok: active === el || composedContains(el, active), kind: kind };
  };

  window.__vtlAgentReadValue = function(el) {
    const kind = window.__vtlAgentKind(el);
    if (kind === "editable") return squash(el.innerText).slice(0, 400);
    if (kind === "select") {
      const opt = el.options[el.selectedIndex];
      return opt ? squash(opt.label || opt.textContent) : "";
    }
    if (kind === "input-checkbox" || kind === "input-radio") return el.checked ? "checked" : "unchecked";
    if ("value" in el) return String(el.value).slice(0, 400);
    return squash(el.innerText).slice(0, 400);
  };

  window.__vtlAgentOptions = function(el) {
    if (!el || el.tagName !== "SELECT") return [];
    return Array.from(el.options).slice(0, 40).map((o) => squash(o.label || o.textContent));
  };

  window.__vtlAgentSelect = function(el, wanted) {
    if (!el || el.tagName !== "SELECT") return { ok: false, reason: "not-select" };
    if (el.disabled) return { ok: false, reason: "disabled" };
    const want = squash(wanted).toLowerCase();
    const opts = Array.from(el.options);
    let idx = opts.findIndex((o) => squash(o.label || o.textContent).toLowerCase() === want);
    if (idx < 0) idx = opts.findIndex((o) => String(o.value).toLowerCase() === want);
    if (idx < 0) idx = opts.findIndex((o) => squash(o.label || o.textContent).toLowerCase().includes(want));
    if (idx < 0) return { ok: false, reason: "no-option" };
    if (opts[idx].disabled) return { ok: false, reason: "option-disabled" };
    el.focus();
    if (el.selectedIndex !== idx) {
      el.selectedIndex = idx;
      el.dispatchEvent(new Event("input", { bubbles: true }));
      el.dispatchEvent(new Event("change", { bubbles: true }));
    }
    return { ok: true, label: squash(opts[idx].label || opts[idx].textContent) };
  };

  window.__vtlAgentScroll = function(el, dir) {
    const cs = window.getComputedStyle(el);
    const vertical = dir !== "left" && dir !== "right";
    const canScroll = vertical
      ? el.scrollHeight > el.clientHeight + 1 && /(auto|scroll|overlay)/.test(cs.overflowY)
      : el.scrollWidth > el.clientWidth + 1 && /(auto|scroll|overlay)/.test(cs.overflowX);
    if (!canScroll) {
      el.scrollIntoView({ block: "center", inline: "nearest" });
      return { container: false };
    }
    const sign = dir === "up" || dir === "left" ? -1 : 1;
    if (vertical) el.scrollBy(0, sign * Math.max(40, Math.round(el.clientHeight * 0.8)));
    else el.scrollBy(sign * Math.max(40, Math.round(el.clientWidth * 0.8)), 0);
    return {
      container: true,
      top: Math.round(el.scrollTop),
      left: Math.round(el.scrollLeft),
      height: el.scrollHeight,
      width: el.scrollWidth
    };
  };

  window.__vtlAgentDescribeAt = function(x, y) {
    return describe(document.elementFromPoint(x, y));
  };

  window.__vtlAgentPageText = function() {
    return document.body ? String(document.body.innerText || "") : "";
  };
})();`
