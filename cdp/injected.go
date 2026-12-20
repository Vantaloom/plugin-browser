package cdp

// IsolatedWorldName is the private execution world invisible to untrusted web page scripts.
const IsolatedWorldName = "vantaloom_ui"

// BindingName is registered ONLY inside IsolatedWorldName via `Runtime.addBinding`.
const BindingName = "__vtlEmit"

// InjectedHelperScript runs inside `vantaloom_ui` isolated world on every document, tracking:
//  1. Pointer cursor style & hovered `<a href>` URL
//  2. Focused `<input>` / `<textarea>` / `contentEditable` caret bounding box for Vantaloom's IME anchor
//  3. Native `<select>` dropdown interception (since OS menus don't render in CDP screencasts)
//  4. Favicon `<link rel*="icon">` updates
//  5. Fast hit-test (`__vtlInspectPoint`), selection copy (`__vtlCopySelection`), and TreeWalker in-page find (`__vtlFind`)
const InjectedHelperScript = `(function() {
  if (window.__vtlInstalled) return;
  window.__vtlInstalled = true;

  const emit = (payload) => {
    try {
      if (typeof window.__vtlEmit === "function") {
        window.__vtlEmit(JSON.stringify(payload));
      }
    } catch (_) {}
  };

  let lastCursor = "default";
  let lastHover = "";
  let lastFavicon = "";
  let lastTitle = "";
  let selectSeq = 0;
  const selectMap = new Map();

  function reportTitle() {
    try {
      const t = document.title || "";
      if (t && t !== lastTitle) {
        lastTitle = t;
        emit({ type: "title", title: t });
      }
    } catch (_) {}
  }

  function installTitleObserver() {
    reportTitle();
    try {
      const target = document.querySelector("head") || document.documentElement;
      if (target) {
        new MutationObserver(reportTitle).observe(target, { subtree: true, childList: true, characterData: true });
      }
    } catch (_) {}
  }

  function reportFavicon() {
    try {
      const link = document.querySelector('link[rel*="icon"][href]');
      const href = link ? link.href : (location.protocol.startsWith("http") ? location.origin + "/favicon.ico" : "");
      if (href && href !== lastFavicon) {
        lastFavicon = href;
        emit({ type: "favicon", url: href });
      }
    } catch (_) {}
  }

  function isEditableEl(el) {
    if (!el || el.nodeType !== 1) return false;
    if (el.isContentEditable) return true;
    const tag = el.tagName;
    if (tag === "TEXTAREA") return !el.disabled && !el.readOnly;
    if (tag === "INPUT") {
      const t = (el.type || "text").toLowerCase();
      const nonText = ["button", "checkbox", "color", "file", "hidden", "image", "radio", "range", "reset", "submit"];
      return !nonText.includes(t) && !el.disabled && !el.readOnly;
    }
    return false;
  }

  function reportCaret() {
    try {
      const active = document.activeElement;
      if (!isEditableEl(active)) {
        emit({ type: "caret", rect: null });
        return;
      }
      if (active.isContentEditable) {
        const sel = window.getSelection();
        if (sel && sel.rangeCount > 0) {
          const r = sel.getRangeAt(0).getBoundingClientRect();
          if (r.height > 0 || r.width > 0) {
            emit({ type: "caret", rect: { x: Math.round(r.left), y: Math.round(r.top), width: Math.max(1, Math.round(r.width)), height: Math.max(14, Math.round(r.height)) } });
            return;
          }
        }
      }
      const r = active.getBoundingClientRect();
      emit({
        type: "caret",
        rect: { x: Math.round(r.left + 8), y: Math.round(r.top + 4), width: 2, height: Math.max(16, Math.min(28, Math.round(r.height - 4))) }
      });
    } catch (_) {}
  }

  document.addEventListener("mousemove", (ev) => {
    try {
      const el = document.elementFromPoint(ev.clientX, ev.clientY);
      let cur = "default";
      let href = "";
      if (el) {
        const cs = window.getComputedStyle(el);
        if (cs && cs.cursor && cs.cursor !== "auto") {
          cur = cs.cursor;
        } else if (el.closest("a[href], button, summary, [role='button']")) {
          cur = "pointer";
        } else if (isEditableEl(el)) {
          cur = "text";
        }
        const a = el.closest("a[href]");
        if (a && a.href) href = a.href;
      }
      if (cur !== lastCursor) {
        lastCursor = cur;
        emit({ type: "cursor", cursor: cur });
      }
      if (href !== lastHover) {
        lastHover = href;
        emit({ type: "hover-link", url: href });
      }
    } catch (_) {}
  }, { capture: true, passive: true });

  document.addEventListener("focusin", reportCaret, true);
  document.addEventListener("focusout", reportCaret, true);
  document.addEventListener("input", reportCaret, true);
  document.addEventListener("mouseup", () => { reportCaret(); setTimeout(reportTitle, 0); }, true);
  document.addEventListener("keyup", () => { reportCaret(); setTimeout(reportTitle, 0); }, true);
  document.addEventListener("change", () => { setTimeout(reportTitle, 0); }, true);
  if (document.readyState === "loading") {
    window.addEventListener("DOMContentLoaded", () => { reportFavicon(); installTitleObserver(); }, { once: true });
  } else {
    reportFavicon();
    installTitleObserver();
  }
  window.addEventListener("load", () => { reportFavicon(); reportTitle(); }, { once: true });

  // Intercept native <select> (single & multiple, with <optgroup>) and native picker <input>s
  // (date, time, datetime-local, month, week, color) whose OS popups never render in CDP screencasts.
  const PICKER_INPUT_TYPES = new Set(["date", "time", "datetime-local", "month", "week", "color"]);
  const pickerMap = new Map();

  function openSelectPopup(el) {
    if (!el || el.disabled) return false;
    el.focus();
    const r = el.getBoundingClientRect();
    const token = "sel-" + (++selectSeq);
    const options = [];
    const optionRefs = [];
    const selectedIndices = [];
    let selectedIndex = -1;

    function pushOption(opt, groupDisabled) {
      const idx = options.length;
      const disabled = Boolean(opt.disabled || groupDisabled);
      options.push({
        label: opt.label || opt.textContent || "",
        disabled,
        isGroup: false
      });
      optionRefs.push(opt);
      if (opt.selected) {
        if (selectedIndex < 0) selectedIndex = idx;
        selectedIndices.push(idx);
      }
    }

    for (const child of Array.from(el.children)) {
      if (child.tagName === "OPTGROUP") {
        options.push({
          label: child.getAttribute("label") || "",
          disabled: true,
          isGroup: true
        });
        optionRefs.push(null);
        for (const opt of Array.from(child.children)) {
          if (opt.tagName === "OPTION") pushOption(opt, child.disabled);
        }
      } else if (child.tagName === "OPTION") {
        pushOption(child, false);
      }
    }

    selectMap.set(token, { el, optionRefs });
    emit({
      type: "select-popup",
      token,
      multiple: Boolean(el.multiple),
      rect: { x: Math.round(r.left), y: Math.round(r.top), width: Math.round(r.width), height: Math.round(r.height) },
      options,
      selectedIndex,
      selectedIndices
    });
    return true;
  }

  function pickerInputTypeOf(el) {
    if (!el || el.tagName !== "INPUT" || el.disabled) return "";
    const t = (el.getAttribute("type") || el.type || "").toLowerCase();
    if (!PICKER_INPUT_TYPES.has(t)) return "";
    if (t !== "color" && el.readOnly) return "";
    return t;
  }

  function openInputPickerPopup(el) {
    const inputType = pickerInputTypeOf(el);
    if (!inputType) return false;
    el.focus();
    const r = el.getBoundingClientRect();
    const token = "pick-" + (++selectSeq);
    pickerMap.set(token, el);
    emit({
      type: "input-picker-popup",
      token,
      inputType,
      currentValue: el.value || (inputType === "color" ? "#000000" : ""),
      minValue: el.min || "",
      maxValue: el.max || "",
      stepValue: el.step || "",
      rect: { x: Math.round(r.left), y: Math.round(r.top), width: Math.round(r.width), height: Math.round(r.height) }
    });
    return true;
  }

  document.addEventListener("mousedown", (ev) => {
    if (ev.button !== 0) return;
    const raw = ev.target && ev.target.closest ? ev.target : null;
    if (!raw) return;
    const sel = raw.closest("select");
    if (sel && !sel.disabled) {
      ev.preventDefault();
      ev.stopPropagation();
      openSelectPopup(sel);
      return;
    }
    const inp = raw.closest("input");
    if (inp && pickerInputTypeOf(inp)) {
      ev.preventDefault();
      ev.stopPropagation();
      openInputPickerPopup(inp);
    }
  }, true);

  document.addEventListener("click", (ev) => {
    const raw = ev.target && ev.target.closest ? ev.target : null;
    if (!raw) return;
    const sel = raw.closest("select");
    if (sel && !sel.disabled) {
      ev.preventDefault();
      ev.stopPropagation();
      return;
    }
    const inp = raw.closest("input");
    if (inp && pickerInputTypeOf(inp)) {
      ev.preventDefault();
      ev.stopPropagation();
      if (ev.detail === 0) openInputPickerPopup(inp);
    }
  }, true);

  document.addEventListener("keydown", (ev) => {
    const active = document.activeElement;
    if (!active) return;
    const openKey = ev.key === " " || ev.key === "Enter" || ev.key === "F4" || (ev.altKey && ev.key === "ArrowDown");
    if (!openKey) return;
    if (active.tagName === "SELECT" && !active.disabled) {
      ev.preventDefault();
      ev.stopPropagation();
      openSelectPopup(active);
    } else if (pickerInputTypeOf(active)) {
      ev.preventDefault();
      ev.stopPropagation();
      openInputPickerPopup(active);
    }
  }, true);

  window.addEventListener("__vtl_picker_open__", (ev) => {
    const target = ev.target;
    if (!target || target.nodeType !== 1) return;
    if (target.tagName === "SELECT") openSelectPopup(target);
    else if (target.tagName === "INPUT") openInputPickerPopup(target);
  }, true);

  window.__vtlApplySelect = function(token, accept, index, indices) {
    const entry = selectMap.get(token);
    selectMap.delete(token);
    if (!entry || !entry.el || !accept) return false;
    const { el, optionRefs } = entry;
    let changed = false;
    if (el.multiple && Array.isArray(indices)) {
      const wanted = new Set();
      for (const idx of indices) {
        const opt = optionRefs[idx];
        if (opt && !opt.disabled) wanted.add(opt);
      }
      for (const opt of Array.from(el.options)) {
        if (opt.disabled) continue;
        const next = wanted.has(opt);
        if (opt.selected !== next) {
          opt.selected = next;
          changed = true;
        }
      }
    } else if (typeof index === "number" && index >= 0 && index < optionRefs.length) {
      const opt = optionRefs[index];
      if (opt && !opt.disabled && !opt.selected) {
        opt.selected = true;
        changed = true;
      }
    }
    if (changed) {
      el.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
      el.dispatchEvent(new Event("change", { bubbles: true, composed: true }));
      reportTitle();
    }
    return true;
  };

  window.__vtlApplyInputPicker = function(token, accept, value) {
    const el = pickerMap.get(token);
    pickerMap.delete(token);
    if (!el || !accept || typeof value !== "string") return false;
    if (el.value !== value) {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      if (setter) setter.call(el, value);
      else el.value = value;
      el.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
      el.dispatchEvent(new Event("change", { bubbles: true, composed: true }));
      reportTitle();
    }
    return true;
  };

  window.__vtlInspectPoint = function(x, y) {
    const el = document.elementFromPoint(x, y);
    if (!el) return { link: "", editable: false };
    const a = el.closest("a[href]");
    return {
      link: a && a.href ? a.href : "",
      editable: isEditableEl(el)
    };
  };

  window.__vtlCopySelection = function() {
    const active = document.activeElement;
    if (active && (active.tagName === "INPUT" || active.tagName === "TEXTAREA")) {
      try {
        const start = active.selectionStart;
        const end = active.selectionEnd;
        if (typeof start === "number" && typeof end === "number" && end > start) {
          return active.value.slice(start, end);
        }
      } catch (_) {}
    }
    const sel = window.getSelection();
    return sel ? sel.toString() : "";
  };

  let findState = { query: "", index: -1 };

  window.__vtlStopFind = function() {
    findState = { query: "", index: -1 };
    return { query: "", active: 0, total: 0, rects: [] };
  };

  window.__vtlFind = function(query, backwards) {
    if (!query) return window.__vtlStopFind();
    const needle = query.toLowerCase();
    const ranges = [];
    if (document.body) {
      const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, {
        acceptNode(node) {
          if (!node.nodeValue || !node.nodeValue.toLowerCase().includes(needle)) return NodeFilter.FILTER_SKIP;
          const p = node.parentElement;
          if (!p) return NodeFilter.FILTER_REJECT;
          const tag = p.tagName;
          if (tag === "SCRIPT" || tag === "STYLE" || tag === "NOSCRIPT" || tag === "TEMPLATE") return NodeFilter.FILTER_REJECT;
          const cs = window.getComputedStyle(p);
          if (cs.display === "none" || cs.visibility === "hidden") return NodeFilter.FILTER_REJECT;
          return NodeFilter.FILTER_ACCEPT;
        }
      });
      let textNode;
      while ((textNode = walker.nextNode()) && ranges.length < 500) {
        const lower = textNode.nodeValue.toLowerCase();
        let pos = 0;
        while (pos <= lower.length - needle.length && ranges.length < 500) {
          const found = lower.indexOf(needle, pos);
          if (found < 0) break;
          const range = document.createRange();
          range.setStart(textNode, found);
          range.setEnd(textNode, found + needle.length);
          const checkRect = range.getBoundingClientRect();
          if (checkRect.width > 0 && checkRect.height > 0) {
            ranges.push(range);
          }
          pos = found + Math.max(1, needle.length);
        }
      }
    }
    const total = ranges.length;
    if (total === 0) {
      findState = { query, index: -1 };
      return { query, active: 0, total: 0, rects: [] };
    }
    let idx = 0;
    if (findState.query === query && findState.index >= 0) {
      idx = backwards ? (findState.index - 1 + total) % total : (findState.index + 1) % total;
    } else {
      idx = backwards ? total - 1 : 0;
    }
    findState = { query, index: idx };

    // Scroll active match into view if outside viewport
    const activeRange = ranges[idx];
    const ar = activeRange.getBoundingClientRect();
    if (ar.top < 0 || ar.bottom > window.innerHeight || ar.left < 0 || ar.right > window.innerWidth) {
      const p = activeRange.startContainer.parentElement;
      if (p && p.scrollIntoView) p.scrollIntoView({ block: "center", inline: "nearest" });
    }

    const rects = [];
    for (let i = 0; i < ranges.length; i++) {
      const r = ranges[i].getBoundingClientRect();
      if (r.bottom < 0 || r.top > window.innerHeight || r.right < 0 || r.left > window.innerWidth) continue;
      rects.push({
        x: Math.round(r.left),
        y: Math.round(r.top),
        width: Math.round(r.width),
        height: Math.round(r.height),
        active: i === idx
      });
    }
    return { query, active: idx + 1, total, rects };
  };
})();`
