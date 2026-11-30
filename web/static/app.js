(function () {
  "use strict";

  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") : "";
  }

  function isRU() {
    return document.documentElement.lang === "ru";
  }

  function uiToast(message, kind) {
    var stack = document.getElementById("akes-toast-stack");
    if (!stack) return;
    var el = document.createElement("div");
    el.className = "akes-toast" + (kind ? " " + kind : "");
    var span = document.createElement("span");
    span.textContent = message;
    var closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "akes-toast-close";
    closeBtn.setAttribute("aria-label", "Close");
    closeBtn.textContent = "×";
    closeBtn.addEventListener("click", function () { el.remove(); });
    el.appendChild(span);
    el.appendChild(closeBtn);
    stack.appendChild(el);
    setTimeout(function () { if (el.parentNode) el.remove(); }, 4500);
  }

  function uiModal(opts) {
    return new Promise(function (resolve) {
      var backdrop = document.getElementById("akes-ui-modal");
      var titleEl = document.getElementById("akes-modal-title");
      var msgEl = document.getElementById("akes-modal-msg");
      var inputEl = document.getElementById("akes-modal-input");
      var okBtn = document.getElementById("akes-modal-ok");
      var cancelBtn = document.getElementById("akes-modal-cancel");
      if (!backdrop || !titleEl || !msgEl || !inputEl || !okBtn || !cancelBtn) {
        resolve(opts.mode === "prompt" ? null : false);
        return;
      }
      titleEl.textContent = opts.title || (isRU() ? "Подтверждение" : "Confirm");
      msgEl.textContent = opts.message || "";
      msgEl.hidden = !opts.message;
      inputEl.hidden = opts.mode !== "prompt";
      inputEl.value = opts.value || "";
      okBtn.textContent = opts.okText || (isRU() ? "Подтвердить" : "Confirm");
      okBtn.className = "btn btn-sm " + (opts.danger ? "btn-danger" : "btn-primary");
      cancelBtn.textContent = opts.cancelText || (isRU() ? "Отмена" : "Cancel");
      backdrop.hidden = false;
      setTimeout(function () {
        if (opts.mode === "prompt") { inputEl.focus(); inputEl.select(); } else { okBtn.focus(); }
      }, 10);

      function cleanup(val) {
        backdrop.hidden = true;
        okBtn.removeEventListener("click", onOk);
        cancelBtn.removeEventListener("click", onCancel);
        backdrop.removeEventListener("click", onBackdrop);
        document.removeEventListener("keydown", onKey);
        resolve(val);
      }
      function onOk() {
        cleanup(opts.mode === "prompt" ? inputEl.value : true);
      }
      function onCancel() {
        cleanup(opts.mode === "prompt" ? null : false);
      }
      function onBackdrop(e) {
        if (e.target === backdrop) onCancel();
      }
      function onKey(e) {
        if (e.key === "Escape") { e.preventDefault(); onCancel(); }
        if (e.key === "Enter" && opts.mode === "prompt") { e.preventDefault(); onOk(); }
      }
      okBtn.addEventListener("click", onOk);
      cancelBtn.addEventListener("click", onCancel);
      backdrop.addEventListener("click", onBackdrop);
      document.addEventListener("keydown", onKey);
    });
  }

  window.akesUI = {
    toast: uiToast,
    confirm: function (opts) { return uiModal(Object.assign({ mode: "confirm" }, opts || {})); },
    prompt: function (opts) { return uiModal(Object.assign({ mode: "prompt" }, opts || {})); },
  };

  document.addEventListener("submit", function (evt) {
    var form = evt.target;
    if (!form || !form.getAttribute) return;
    var msg = form.getAttribute("data-akes-confirm");
    if (!msg || form.dataset.akesConfirmed === "1") return;
    evt.preventDefault();
    uiModal({
      mode: "confirm",
      title: form.getAttribute("data-akes-confirm-title") || (isRU() ? "Подтверждение" : "Confirm"),
      message: msg,
      danger: form.getAttribute("data-akes-danger") === "1",
    }).then(function (ok) {
      if (ok) {
        form.dataset.akesConfirmed = "1";
        form.submit();
      }
    });
  });

  // Register minimal static-only PWA service worker
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(function () {});
  }

  function setSidebarOpen(open) {
    var sb = document.getElementById("akes-sidebar");
    var bd = document.getElementById("akes-sidebar-backdrop");
    if (!sb) return;
    sb.classList.toggle("open", open);
    if (bd) bd.classList.toggle("open", open);
    document.body.classList.toggle("sidebar-open", open);
  }

  window.akesCloseSidebar = function () {
    setSidebarOpen(false);
  };

  window.akesToggleSidebar = function () {
    var sb = document.getElementById("akes-sidebar");
    if (!sb) return;
    setSidebarOpen(!sb.classList.contains("open"));
  };

  document.addEventListener("keydown", function (evt) {
    if (evt.key === "Escape") {
      setSidebarOpen(false);
    }
  });

  (function initMobileSidebarAutoClose() {
    var sb = document.getElementById("akes-sidebar");
    if (!sb) return;
    sb.addEventListener("click", function (evt) {
      if (window.innerWidth <= 820 && evt.target.closest("a.nav-link, a.history-item")) {
        setSidebarOpen(false);
      }
    });
  })();

  (function initPWAInstall() {
    var installBtn = document.getElementById("akes-install-btn");
    if (!installBtn) return;
    var isStandalone = window.matchMedia("(display-mode: standalone)").matches || window.navigator.standalone === true;
    if (isStandalone) return;

    var deferredPrompt = null;
    window.addEventListener("beforeinstallprompt", function (evt) {
      evt.preventDefault();
      deferredPrompt = evt;
      installBtn.hidden = false;
    });
    window.addEventListener("appinstalled", function () {
      deferredPrompt = null;
      installBtn.hidden = true;
    });

    var ua = window.navigator.userAgent || "";
    var isIOS = (/iPhone|iPad|iPod/i.test(ua) || (window.navigator.platform === "MacIntel" && window.navigator.maxTouchPoints > 1)) && !window.MSStream;
    if (isIOS) {
      installBtn.hidden = false;
    }

    installBtn.addEventListener("click", function () {
      if (deferredPrompt) {
        deferredPrompt.prompt();
        deferredPrompt.userChoice.then(function (choice) {
          if (choice && choice.outcome === "accepted") {
            installBtn.hidden = true;
          }
          deferredPrompt = null;
        }).catch(function () {});
        return;
      }
      if (isIOS) {
        var hint = installBtn.getAttribute("data-ios-hint") || "Tap Share -> Add to Home Screen.";
        showToast(hint, 4500);
      }
    });
  })();

  (function initVisualViewportSync() {
    var vv = window.visualViewport;
    if (!vv) return;
    var root = document.documentElement;
    var baseH = window.innerHeight;
    var sync = function () {
      if (window.innerHeight > baseH) baseH = window.innerHeight;
      var kbOpen = (baseH - vv.height > 100) || (window.innerHeight - vv.height > 80);
      if (kbOpen) {
        root.classList.add("keyboard-open");
        root.style.setProperty("--app-vh", Math.round(vv.height) + "px");
        if (window.scrollY !== 0 || window.scrollX !== 0) {
          window.scrollTo(0, 0);
        }
      } else {
        root.classList.remove("keyboard-open");
        root.style.removeProperty("--app-vh");
      }
    };
    vv.addEventListener("resize", sync);
    vv.addEventListener("scroll", function () {
      if (root.classList.contains("keyboard-open") && (window.scrollY !== 0 || vv.offsetTop !== 0)) {
        window.scrollTo(0, 0);
      }
    });
    document.addEventListener("focusin", function (evt) {
      if (evt.target && evt.target.id === "akes-chat-input") {
        setTimeout(function () {
          sync();
          window.scrollTo(0, 0);
          var msgs = document.getElementById("akes-messages");
          if (msgs) msgs.scrollTop = msgs.scrollHeight;
        }, 60);
      }
    });
    window.addEventListener("orientationchange", function () {
      baseH = 0;
      root.classList.remove("keyboard-open");
      root.style.removeProperty("--app-vh");
      setTimeout(function () {
        baseH = window.innerHeight;
        sync();
      }, 150);
    });
  })();

  // Safe lightweight markdown + fenced code block renderer
  function escapeHTML(str) {
    return str.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
  }

  var ICON_COPY = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="14" x="8" y="8" rx="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/></svg>';
  var ICON_CHECK = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';
  var ICON_EDIT = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>';
  var ICON_RETRY = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/></svg>';
  var ICON_DEL = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/></svg>';

  function tryRenderAdaptiveComponent(lang, raw) {
    if (!raw) return "";
    var l = (lang || "").toLowerCase();
    var supported = {
      "metrics": 1, "status": 1, "status_list": 1, "callout": 1, "progress": 1,
      "checklist": 1, "chart": 1, "line_chart": 1, "bar_chart": 1,
      "diagram": 1, "architecture": 1, "flowchart": 1, "sequence": 1, "breakdown": 1
    };
    if (!supported[l]) return "";

    var obj = null;
    try {
      if (raw.charAt(0) === "{" || raw.charAt(0) === "[") {
        obj = JSON.parse(raw);
      }
    } catch (_) {
      return "";
    }
    if (!obj) return "";

    var type = (obj && obj.type) || l;

    // 1. Metrics Grid
    if (type === "metrics") {
      var items = Array.isArray(obj) ? obj : (obj.items || (obj.label ? [obj] : []));
      if (!items.length) return "";
      var plainParts = [];
      var html = '<div class="adaptive-metrics-grid"';
      var inner = "";
      items.forEach(function (m) {
        var label = escapeHTML(String(m.label || ""));
        var val = escapeHTML(String(m.value !== undefined ? m.value : ""));
        var unit = m.unit ? '<span class="adaptive-metric-unit">' + escapeHTML(String(m.unit)) + '</span>' : '';
        var sub = m.sub || m.delta || m.description ? '<div class="adaptive-metric-sub">' + escapeHTML(String(m.sub || m.delta || m.description)) + '</div>' : '';
        inner += '<div class="adaptive-metric-card"><div class="adaptive-metric-label">' + label + '</div><div class="adaptive-metric-value">' + val + ' ' + unit + '</div>' + sub + '</div>';
        plainParts.push(label + ": " + val + (m.unit ? " " + m.unit : ""));
      });
      html += ' data-plain-text="[Метрики: ' + escapeHTML(plainParts.join(", ")) + ']">' + inner + '</div>';
      return html;
    }

    // 2. Status List
    if (type === "status" || type === "status_list") {
      var sItems = Array.isArray(obj) ? obj : (obj.items || (obj.name ? [obj] : []));
      if (!sItems.length) return "";
      var sPlain = [];
      var sHtml = '<div class="adaptive-status-grid"';
      var sInner = "";
      sItems.forEach(function (s) {
        var name = escapeHTML(String(s.name || ""));
        var status = String(s.status || s.state || "").toLowerCase();
        var label = escapeHTML(String(s.label || s.status || s.state || ""));
        var dotClass = (status === "running" || status === "ok" || status === "active" || status === "работает" || status === "success") ? "status-ok" : ((status === "warning" || status === "degraded") ? "status-warn" : "status-err");
        sInner += '<div class="adaptive-status-item"><span class="adaptive-status-dot ' + dotClass + '"></span><span class="adaptive-status-name">' + name + '</span><span class="adaptive-status-badge">' + label + '</span></div>';
        sPlain.push(name + ": " + label);
      });
      sHtml += ' data-plain-text="[Сервисы: ' + escapeHTML(sPlain.join(", ")) + ']">' + sInner + '</div>';
      return sHtml;
    }

    // 3. Callout Notice
    if (type === "callout") {
      var lvl = (obj.level || "info").toLowerCase();
      var icon = (lvl === "warning" || lvl === "warn") ? "⚠️" : ((lvl === "error" || lvl === "danger") ? "🛑" : ((lvl === "success") ? "✓" : "ℹ️"));
      var titleText = obj.title ? String(obj.title) : "";
      var bodyText = obj.text || obj.content || obj.description ? String(obj.text || obj.content || obj.description) : "";
      var titleHtml = titleText ? '<div class="adaptive-callout-title">' + icon + ' ' + escapeHTML(titleText) + '</div>' : '';
      var bodyHtml = escapeHTML(bodyText);
      var cPlain = "[" + lvl.toUpperCase() + (titleText ? ": " + titleText : "") + " - " + bodyText + "]";
      return '<div class="adaptive-callout adaptive-callout-' + escapeHTML(lvl) + '" data-plain-text="' + escapeHTML(cPlain) + '">' + titleHtml + '<div class="adaptive-callout-body">' + bodyHtml + '</div></div>';
    }

    // 4. Progress Bar
    if (type === "progress") {
      var pct = Math.max(0, Math.min(100, Number(obj.percent !== undefined ? obj.percent : (obj.value || 0))));
      var pLabel = escapeHTML(String(obj.label || (isRU() ? "Прогресс" : "Progress")));
      var pStatus = obj.status ? '<span class="adaptive-progress-val">' + escapeHTML(String(obj.status)) + '</span>' : '<span class="adaptive-progress-val">' + pct + '%</span>';
      var prPlain = "[" + (obj.label || "Прогресс") + ": " + pct + "%" + (obj.status ? " (" + obj.status + ")" : "") + "]";
      return '<div class="adaptive-progress-wrap" data-plain-text="' + escapeHTML(prPlain) + '"><div class="adaptive-progress-header"><span class="adaptive-progress-title">' + pLabel + '</span>' + pStatus + '</div><div class="adaptive-progress-bar"><div class="adaptive-progress-fill" style="width:' + pct + '%"></div></div></div>';
    }

    // 5. Checklist
    if (type === "checklist") {
      var cItems = Array.isArray(obj) ? obj : (obj.items || []);
      var chkPlain = [];
      var cHtml = '<div class="adaptive-checklist"';
      var cInner = "";
      cItems.forEach(function (c) {
        var isDone = !!(c.done || c.checked || c.status === "done" || c.status === "completed");
        var cText = escapeHTML(String(c.text || c.title || ""));
        cInner += '<div class="adaptive-check-item ' + (isDone ? "is-done" : "") + '"><span class="adaptive-check-box">' + (isDone ? "✓" : "○") + '</span><span class="adaptive-check-text">' + cText + '</span></div>';
        chkPlain.push((isDone ? "[x] " : "[ ] ") + (c.text || c.title || ""));
      });
      cHtml += ' data-plain-text="[Задачи:\n' + escapeHTML(chkPlain.join("\n")) + ']">' + cInner + '</div>';
      return cHtml;
    }

    // 6. Charts (Line & Bar with SVG)
    if (type === "chart" || type === "line_chart" || type === "bar_chart") {
      var title = obj.title ? escapeHTML(String(obj.title)) : "";
      var labels = Array.isArray(obj.labels) ? obj.labels : [];
      var series = Array.isArray(obj.series) ? obj.series : [];
      if (!series.length && Array.isArray(obj.items)) {
        // Single series format
        labels = obj.items.map(function (it) { return it.label || it.name || ""; });
        series = [{ name: obj.name || "Value", data: obj.items.map(function (it) { return Number(it.value || 0); }), color: "var(--primary)" }];
      }
      if (!series.length || !labels.length) return "";

      var colors = ["#3b82f6", "#10b981", "#f59e0b", "#8b5cf6", "#ec4899"];
      var maxVal = 0;
      series.forEach(function (s) {
        (s.data || []).forEach(function (v) { if (Number(v) > maxVal) maxVal = Number(v); });
      });
      if (maxVal <= 0) maxVal = 100;

      var svgW = 400;
      var svgH = 140;
      var padLeft = 35;
      var padBottom = 25;
      var padTop = 15;
      var padRight = 15;
      var plotW = svgW - padLeft - padRight;
      var plotH = svgH - padTop - padBottom;

      var svg = '<svg class="adaptive-chart-svg" viewBox="0 0 ' + svgW + ' ' + svgH + '">';
      // Gridlines
      for (var gi = 0; gi <= 4; gi++) {
        var gy = padTop + (plotH * gi) / 4;
        var gVal = Math.round(maxVal - (maxVal * gi) / 4);
        svg += '<line x1="' + padLeft + '" y1="' + gy + '" x2="' + (svgW - padRight) + '" y2="' + gy + '" stroke="var(--border)" stroke-dasharray="2,2" />';
        svg += '<text x="' + (padLeft - 5) + '" y="' + (gy + 3) + '" font-size="9" fill="var(--muted-foreground)" text-anchor="end">' + gVal + '</text>';
      }

      var numPts = labels.length;
      var stepX = plotW / Math.max(1, numPts - 1);

      // X-axis labels
      labels.forEach(function (lbl, li) {
        var lx = padLeft + li * stepX;
        svg += '<text x="' + lx + '" y="' + (svgH - 8) + '" font-size="9" fill="var(--muted-foreground)" text-anchor="middle">' + escapeHTML(String(lbl)) + '</text>';
      });

      var isBar = type === "bar_chart" || obj.kind === "bar";
      var legendHtml = '<div class="adaptive-chart-legend">';
      var chPlain = [obj.title || "График"];

      series.forEach(function (s, si) {
        var color = s.color || colors[si % colors.length];
        var sName = escapeHTML(String(s.name || "Series " + (si + 1)));
        legendHtml += '<div class="adaptive-chart-legend-item"><span class="adaptive-chart-chip" style="background:' + color + '"></span><span>' + sName + '</span></div>';

        var pts = [];
        (s.data || []).forEach(function (val, di) {
          var vx = padLeft + di * stepX;
          var vy = padTop + plotH - (Math.max(0, Number(val)) / maxVal) * plotH;
          pts.push(vx + "," + vy);
          chPlain.push(sName + " (" + labels[di] + "): " + val + (s.unit || ""));
        });

        if (isBar) {
          var barW = Math.max(4, (plotW / numPts) * 0.45);
          var offset = (si - (series.length - 1) / 2) * (barW + 2);
          (s.data || []).forEach(function (val, di) {
            var bx = padLeft + di * (plotW / (numPts - 1 || 1)) - barW / 2 + offset;
            var bH = (Math.max(0, Number(val)) / maxVal) * plotH;
            var by = padTop + plotH - bH;
            svg += '<rect x="' + bx + '" y="' + by + '" width="' + barW + '" height="' + bH + '" fill="' + color + '" rx="2" />';
          });
        } else {
          // Line and points
          if (pts.length > 1) {
            svg += '<polyline fill="none" stroke="' + color + '" stroke-width="2" points="' + pts.join(" ") + '" stroke-linecap="round" stroke-linejoin="round" />';
          }
          (s.data || []).forEach(function (val, di) {
            var cx = padLeft + di * stepX;
            var cy = padTop + plotH - (Math.max(0, Number(val)) / maxVal) * plotH;
            svg += '<circle cx="' + cx + '" cy="' + cy + '" r="3" fill="' + color + '" /><title>' + sName + ' (' + labels[di] + '): ' + val + '</title>';
          });
        }
      });
      legendHtml += '</div>';
      svg += '</svg>';

      var titleHtml = title ? '<div class="adaptive-chart-title">' + title + '</div>' : '';
      return '<div class="adaptive-chart-wrap" data-plain-text="[' + escapeHTML(chPlain.join(", ")) + ']"><div class="adaptive-chart-header">' + titleHtml + legendHtml + '</div><div class="adaptive-chart-body">' + svg + '</div></div>';
    }

    // 7. Architecture / Process Diagrams & Flows
    if (type === "diagram" || type === "architecture" || type === "flowchart") {
      var dTitle = obj.title ? escapeHTML(String(obj.title)) : "";
      var nodes = Array.isArray(obj.nodes) ? obj.nodes : [];
      var edges = Array.isArray(obj.edges) ? obj.edges : [];
      if (!nodes.length) return "";

      var isVertical = obj.direction === "vertical" || obj.layout === "vertical";
      var dPlain = [obj.title || "Диаграмма"];
      var flowHtml = '<div class="adaptive-diagram-flow' + (isVertical ? " vertical" : "") + '">';

      nodes.forEach(function (n, idx) {
        var nId = n.id || String(idx);
        var nLabel = escapeHTML(String(n.label || n.name || nId));
        var nSub = n.sub || n.description ? '<div class="adaptive-diagram-node-sub">' + escapeHTML(String(n.sub || n.description)) + '</div>' : '';
        var nIcon = n.icon ? '<div class="adaptive-diagram-node-icon">' + escapeHTML(String(n.icon)) + '</div>' : '';
        flowHtml += '<div class="adaptive-diagram-node" data-node-id="' + escapeHTML(nId) + '">' + nIcon + '<div class="adaptive-diagram-node-label">' + nLabel + '</div>' + nSub + '</div>';
        dPlain.push(n.label || n.name || nId);

        if (idx < nodes.length - 1) {
          var edgeLabel = "";
          edges.forEach(function (e) {
            if (e.from === nId) edgeLabel = e.label || "";
          });
          var arrowSymbol = isVertical ? "↓" : "→";
          var aLabelHtml = edgeLabel ? '<span class="adaptive-diagram-arrow-label">' + escapeHTML(edgeLabel) + '</span>' : '';
          flowHtml += '<div class="adaptive-diagram-arrow">' + aLabelHtml + '<span class="adaptive-diagram-arrow-sym">' + arrowSymbol + '</span></div>';
        }
      });
      flowHtml += '</div>';

      var dHeader = dTitle ? '<div class="adaptive-diagram-title">' + dTitle + '</div>' : '';
      return '<div class="adaptive-diagram-wrap" data-plain-text="[' + escapeHTML(dPlain.join(" -> ")) + ']">' + dHeader + flowHtml + '</div>';
    }

    // 8. Sequence Steps
    if (type === "sequence") {
      var sqTitle = obj.title ? '<div class="adaptive-chart-title">' + escapeHTML(String(obj.title)) + '</div>' : '';
      var steps = Array.isArray(obj.steps) ? obj.steps : [];
      if (!steps.length) return "";
      var sqPlain = [obj.title || "Последовательность"];
      var sqHtml = '<div class="adaptive-sequence-wrap"';
      var sqInner = sqTitle;
      steps.forEach(function (st, idx) {
        var num = st.step || (idx + 1);
        var sTitle = escapeHTML(String(st.title || st.name || "Шаг " + num));
        var sText = st.text || st.description ? '<div class="adaptive-sequence-text">' + escapeHTML(String(st.text || st.description)) + '</div>' : '';
        sqInner += '<div class="adaptive-sequence-step"><div class="adaptive-sequence-num">' + num + '</div><div class="adaptive-sequence-content"><div class="adaptive-sequence-title">' + sTitle + '</div>' + sText + '</div></div>';
        sqPlain.push(num + ". " + (st.title || st.name || "") + ": " + (st.text || st.description || ""));
      });
      sqHtml += ' data-plain-text="[' + escapeHTML(sqPlain.join("; ")) + ']">' + sqInner + '</div>';
      return sqHtml;
    }

    // 9. Breakdown Distribution Bar
    if (type === "breakdown" || type === "distribution") {
      var bTitle = obj.title ? '<div class="adaptive-chart-title">' + escapeHTML(String(obj.title)) + '</div>' : '';
      var bItems = Array.isArray(obj.items) ? obj.items : [];
      if (!bItems.length) return "";
      var brColors = ["#3b82f6", "#10b981", "#f59e0b", "#ef4444", "#8b5cf6"];
      var barInner = "";
      var legInner = '<div class="adaptive-chart-legend">';
      var bPlain = [obj.title || "Распределение"];

      bItems.forEach(function (it, idx) {
        var col = it.color || brColors[idx % brColors.length];
        var pct = Math.max(0, Math.min(100, Number(it.percent || it.value || 0)));
        var label = escapeHTML(String(it.label || it.name || ""));
        barInner += '<div class="adaptive-breakdown-segment" style="width:' + pct + '%; background:' + col + '" title="' + label + ': ' + pct + '%"></div>';
        legInner += '<div class="adaptive-chart-legend-item"><span class="adaptive-chart-chip" style="background:' + col + '"></span><span>' + label + ' (' + pct + '%)</span></div>';
        bPlain.push(it.label + ": " + pct + "%");
      });
      legInner += '</div>';

      return '<div class="adaptive-breakdown-wrap" data-plain-text="[' + escapeHTML(bPlain.join(", ")) + ']">' + bTitle + '<div class="adaptive-breakdown-bar">' + barInner + '</div>' + legInner + '</div>';
    }

    return "";
  }

  function renderMarkdownSegment(text) {
    if (!text) return "";
    var parts = text.split(/```/);
    var out = "";
    for (var i = 0; i < parts.length; i++) {
      if (i % 2 === 1) {
        var langMatch = parts[i].match(/^([a-zA-Z0-9_+-]*)\n/);
        var lang = (langMatch ? langMatch[1] : "").toLowerCase();
        var block = langMatch ? parts[i].slice(langMatch[0].length) : parts[i];
        var adaptiveHtml = tryRenderAdaptiveComponent(lang, block.trim());
        if (adaptiveHtml) {
          out += adaptiveHtml;
          continue;
        }
        var cid = "code_" + Math.random().toString(36).slice(2, 9);
        var langHtml = lang ? '<span class="code-lang">' + escapeHTML(lang) + "</span>" : "";
        out += '<div class="code-wrap">' + langHtml + '<button type="button" class="btn btn-sm copy-btn" data-copy-target="' + cid + '" title="Копировать код" aria-label="Копировать код">' + ICON_COPY + '</button><pre><code id="' + cid + '">' + escapeHTML(block) + "</code></pre></div>";
      } else {
        var seg = escapeHTML(parts[i]);

        // Render Markdown tables (with or without boundary pipes)
        seg = seg.replace(/(?:^|\n)((?:[ \t]*\|?[^\n|]+\|.+[ \t]*\n)[ \t]*\|?[ \t:|-]+(?:\|[ \t:|-]+)+[ \t]*(?:\n[ \t]*\|?[^\n|]+\|.+[ \t]*)*)/g, function (_, tbl) {
          var rows = tbl.trim().split("\n");
          if (rows.length < 2) return _;
          function parseCells(line) {
            return line.replace(/^[ \t]*\||[\|][ \t]*$/g, "").split("|").map(function (c) { return c.trim(); });
          }
          var sepCells = parseCells(rows[1]);
          var isSep = sepCells.length > 0 && sepCells.every(function (c) { return /^[:\s|-]+$/.test(c) && c.indexOf("-") >= 0; });
          if (!isSep) return _;
          var hdr = parseCells(rows[0]);
          var html = '<div class="md-table-wrap"><table class="md-table"><thead><tr>';
          hdr.forEach(function (h) { html += "<th>" + h + "</th>"; });
          html += "</tr></thead><tbody>";
          for (var r = 2; r < rows.length; r++) {
            var cells = parseCells(rows[r]);
            html += "<tr>";
            cells.forEach(function (c) { html += "<td>" + c + "</td>"; });
            html += "</tr>";
          }
          html += "</tbody></table></div>";
          return "\n" + html;
        });

        // Render unfenced adaptive blocks (e.g. metrics {"items":...} or callout {"title":...})
        seg = seg.replace(/(?:^|\n)[ \t]*(metrics|status|status_list|callout|progress|checklist|breakdown|chart|bar_chart)\s+([{\[][\s\S]*?[}\]])(?=[ \t]*(?:\n|$))/g, function (match, kind, escapedJson) {
          var unescaped = escapedJson.replace(/&quot;/g, '"').replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>');
          var rendered = tryRenderAdaptiveComponent(kind, unescaped.trim());
          return rendered ? "\n" + rendered + "\n" : match;
        });

        // Render pseudo-XML callouts (<callout type="...">...</callout>)
        seg = seg.replace(/&lt;callout(?:\s+type=&quot;([a-zA-Z0-9_-]+)&quot;)?&gt;([\s\S]*?)&lt;\/callout&gt;/gi, function (_, tag, body) {
          var lvl = (tag || "info").toLowerCase();
          if (lvl === "warn") lvl = "warning";
          var icon = (lvl === "warning") ? "⚠️" : ((lvl === "error" || lvl === "danger") ? "🛑" : ((lvl === "success") ? "✓" : "ℹ️"));
          return '<div class="adaptive-callout adaptive-callout-' + lvl + '"><div class="adaptive-callout-title">' + icon + ' [' + lvl.toUpperCase() + ']</div><div class="adaptive-callout-body">' + (body || "").trim() + '</div></div>';
        });

        // Render pseudo-XML status (<status state="...">...</status>)
        seg = seg.replace(/&lt;status(?:\s+state=&quot;([a-zA-Z0-9_-]+)&quot;)?&gt;([\s\S]*?)&lt;\/status&gt;/gi, function (_, state, body) {
          var st = (state || "running").toLowerCase();
          var dotClass = (st === "running" || st === "ok" || st === "active" || st === "success") ? "status-ok" : ((st === "warning" || st === "degraded") ? "status-warn" : "status-err");
          return '<div class="adaptive-status-grid"><div class="adaptive-status-item"><span class="adaptive-status-dot ' + dotClass + '"></span><span class="adaptive-status-name">' + (body || "").trim() + '</span><span class="adaptive-status-badge">' + st + '</span></div></div>';
        });

        // Render pseudo-XML checklist (<checklist>...</checklist>)
        seg = seg.replace(/&lt;checklist&gt;([\s\S]*?)&lt;\/checklist&gt;/gi, function (_, body) {
          var lines = (body || "").trim().split("\n");
          var cHtml = '<div class="adaptive-checklist">';
          lines.forEach(function (ln) {
            var trimmed = ln.trim();
            if (!trimmed) return;
            var isDone = trimmed.indexOf("✓") === 0 || trimmed.indexOf("[x]") === 0;
            var text = trimmed.replace(/^[○•\-\*✓]\s*|^\[[ xX]\]\s*/, "");
            cHtml += '<div class="adaptive-check-item ' + (isDone ? "is-done" : "") + '"><span class="adaptive-check-box">' + (isDone ? "✓" : "○") + '</span><span class="adaptive-check-text">' + text + '</span></div>';
          });
          cHtml += '</div>';
          return cHtml;
        });

        // Render GitHub-style blockquote callouts (> [!WARNING], > [!NOTE], etc.)
        seg = seg.replace(/^&gt; \[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*(?:\n&gt;[ \t]*(.*))?/gm, function (_, tag, body) {
          var lvl = "info";
          if (tag === "WARNING" || tag === "CAUTION") lvl = "warning";
          if (tag === "TIP" || tag === "IMPORTANT") lvl = "success";
          return '<div class="adaptive-callout adaptive-callout-' + lvl + '"><div class="adaptive-callout-title">[' + tag + ']</div><div class="adaptive-callout-body">' + (body || "") + '</div></div>';
        });
        // Render markdown task list items
        seg = seg.replace(/^[ \t]*- \[([ xX])\] (.+)$/gm, function (_, chk, txt) {
          var isDone = chk === "x" || chk === "X";
          return '<div class="adaptive-check-item ' + (isDone ? "is-done" : "") + '"><span class="adaptive-check-box">' + (isDone ? "✓" : "○") + '</span><span class="adaptive-check-text">' + txt + '</span></div>';
        });
        seg = seg.replace(/^---$/gm, '<hr class="md-hr">');
        seg = seg.replace(/^### (.+)$/gm, "<h4>$1</h4>");
        seg = seg.replace(/^## (.+)$/gm, "<h3>$1</h3>");
        seg = seg.replace(/^# (.+)$/gm, "<h3>$1</h3>");
        seg = seg.replace(/^&gt; (.+)$/gm, "<blockquote>$1</blockquote>");
        seg = seg.replace(/`([^`]+)`/g, "<code>$1</code>");
        seg = seg.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
        seg = seg.replace(/(^|[^*])\*([^*\n]+)\*(?!\*)/g, "$1<em>$2</em>");
        seg = seg.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
        out += seg;
      }
    }
    return out;
  }

  function renderSafeMarkdown(text) {
    if (!text) return "";
    var out = "";
    var rest = text;
    while (rest.length > 0) {
      var sIdx = rest.indexOf("<think>");
      if (sIdx === -1) {
        out += renderMarkdownSegment(rest);
        break;
      }
      if (sIdx > 0) {
        out += renderMarkdownSegment(rest.slice(0, sIdx));
      }
      var afterOpen = rest.slice(sIdx + 7);
      var eIdx = afterOpen.indexOf("</think>");
      if (eIdx === -1) {
        out += '<details class="thinking-block" open><summary>Мысли...</summary><div class="thinking-content">' + escapeHTML(afterOpen.trim()) + "</div></details>";
        break;
      }
      var thinkBody = afterOpen.slice(0, eIdx).trim();
      if (thinkBody) {
        out += '<details class="thinking-block"><summary>Мысли</summary><div class="thinking-content">' + escapeHTML(thinkBody) + "</div></details>";
      }
      rest = afterOpen.slice(eIdx + 8).replace(/^\n+/, "");
    }
    return out;
  }

  document.querySelectorAll(".msg-body[data-md='1']").forEach(function (el) {
    el.innerHTML = renderSafeMarkdown(el.textContent || "");
  });

  // Group consecutive server-rendered agent activity into a single 3-level collapsible widget
  (function groupHistoryTools() {
    var list = document.getElementById("akes-messages");
    if (!list) return;
    var nodes = Array.from(list.children);
    var run = [];
    var firstTarget = null;

    function flushRun() {
      if (run.length === 0) return;
      var totalOps = 0;
      var det = document.createElement("details");
      det.className = "agent-activity";
      det.open = false; // Level 1 is collapsed by default

      var inner = document.createElement("div");
      inner.className = "activity-list";

      run.forEach(function (el) {
        if (el.classList.contains("msg-tool")) {
          totalOps++;
          var toolName = el.dataset.tool || (el.querySelector("strong") && el.querySelector("strong").textContent) || "tool";
          var fullText = (el.textContent || "").trim();
          var colonIdx = fullText.indexOf(":");
          var preview = colonIdx >= 0 ? fullText.slice(colonIdx + 1).trim() : fullText;
          var isErr = preview.indexOf("ERROR") === 0 || el.classList.contains("tool-error");

          var opItem = document.createElement("div");
          opItem.className = "activity-op-item " + (isErr ? "status-err" : "status-ok");

          var row = document.createElement("div");
          row.className = "activity-op-row";

          var icon = document.createElement("span");
          icon.className = "activity-op-icon";
          icon.textContent = isErr ? "✕" : "✓";

          var name = document.createElement("span");
          name.className = "activity-op-name";
          name.textContent = toolName;

          var desc = document.createElement("span");
          desc.className = "activity-op-desc";
          desc.textContent = preview.length > 90 ? preview.slice(0, 90) + "…" : preview;

          row.appendChild(icon);
          row.appendChild(name);
          row.appendChild(desc);
          opItem.appendChild(row);

          // Level 3: technical details (if preview is structured or has output)
          if (preview.length > 20 || preview.indexOf("{") >= 0 || preview.indexOf("\n") >= 0) {
            var tech = document.createElement("details");
            tech.className = "activity-op-tech";
            var techSum = document.createElement("summary");
            techSum.textContent = isRU() ? "Технические подробности" : "Technical details";
            var pre = document.createElement("pre");
            var code = document.createElement("code");
            code.textContent = preview;
            pre.appendChild(code);
            tech.appendChild(techSum);
            tech.appendChild(pre);
            opItem.appendChild(tech);
          }
          inner.appendChild(opItem);
        } else if (el.classList.contains("msg-intermediate") || el.dataset.intermediate === "1") {
          var bEl = el.querySelector(".msg-body");
          var txt = bEl ? (bEl.textContent || "").trim() : "";
          if (txt) {
            var planItem = document.createElement("div");
            planItem.className = "activity-op-item activity-plan-item";
            var pRow = document.createElement("div");
            pRow.className = "activity-op-row";
            var pIcon = document.createElement("span");
            pIcon.className = "activity-op-icon";
            pIcon.textContent = "💡";
            var pText = document.createElement("span");
            pText.className = "activity-op-desc";
            pText.textContent = txt;
            pRow.appendChild(pIcon);
            pRow.appendChild(pText);
            planItem.appendChild(pRow);
            inner.appendChild(planItem);
          }
        }
      });

      var label = totalOps > 0
        ? (isRU()
            ? ("⚙ Выполнено " + totalOps + (totalOps === 1 ? " операция" : (totalOps > 1 && totalOps < 5 ? " операции" : " операций")))
            : ("⚙ Completed " + totalOps + " operation" + (totalOps === 1 ? "" : "s")))
        : (isRU() ? "⚙ Ход решения" : "⚙ Agent steps");
      var sum = document.createElement("summary");
      sum.className = "activity-summary";
      sum.textContent = label;

      det.appendChild(sum);
      det.appendChild(inner);

      // Insert det BEFORE removing run elements so firstTarget is still attached to its parent
      if (inner.children.length > 0) {
        if (firstTarget && firstTarget.parentNode) {
          firstTarget.parentNode.insertBefore(det, firstTarget);
        } else if (list.firstChild) {
          list.insertBefore(det, list.firstChild);
        } else {
          list.appendChild(det);
        }
      }

      run.forEach(function (el) {
        el.remove();
      });
      run = [];
      firstTarget = null;
    }

    nodes.forEach(function (el) {
      if (el.classList.contains("msg-tool") || el.classList.contains("msg-intermediate") || el.dataset.intermediate === "1") {
        if (run.length === 0) firstTarget = el;
        run.push(el);
      } else {
        flushRun();
      }
    });
    flushRun();
  })();

  function showToast(msg, durationMs) {
    var old = document.querySelector(".akes-toast");
    if (old) old.remove();
    var t = document.createElement("div");
    t.className = "akes-toast";
    t.textContent = msg;
    document.body.appendChild(t);
    setTimeout(function () { t.classList.add("show"); }, 10);
    setTimeout(function () {
      t.classList.remove("show");
      setTimeout(function () { if (t.parentNode) t.parentNode.removeChild(t); }, 200);
    }, durationMs || 1400);
  }

  function copyText(text, btn) {
    function markDone() {
      if (btn) {
        btn.classList.add("is-copied");
        var prevHTML = btn.innerHTML;
        btn.innerHTML = ICON_CHECK;
        setTimeout(function () {
          btn.classList.remove("is-copied");
          btn.innerHTML = prevHTML;
        }, 1300);
      }
      showToast("Скопировано в буфер обмена");
    }
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(markDone).catch(fallbackCopy);
      return;
    }
    fallbackCopy();
    function fallbackCopy() {
      var ta = document.createElement("textarea");
      ta.value = text;
      ta.setAttribute("readonly", "");
      ta.style.position = "fixed";
      ta.style.left = "-9999px";
      ta.style.top = "0";
      document.body.appendChild(ta);
      ta.select();
      ta.setSelectionRange(0, text.length);
      var ok = false;
      try { ok = document.execCommand("copy"); } catch (_) {}
      document.body.removeChild(ta);
      if (ok) markDone();
    }
  }

  document.addEventListener("click", function (evt) {
    var btn = evt.target.closest("[data-copy-target]");
    if (!btn) return;
    var target = document.getElementById(btn.getAttribute("data-copy-target"));
    if (!target) return;
    copyText(target.textContent || "", btn);
  });

  // Sidebar 3-dot conversation menu (pin, rename, delete)
  (function initSidebarHistoryMenus() {
    function closeHistoryMenus(except) {
      document.querySelectorAll(".history-menu").forEach(function (m) {
        if (m === except) return;
        m.hidden = true;
        var wrap = m.closest(".history-menu-wrap");
        var btn = wrap ? wrap.querySelector("[data-conv-menu]") : null;
        if (btn) btn.setAttribute("aria-expanded", "false");
      });
    }
    document.addEventListener("click", function (evt) {
      var menuBtn = evt.target.closest("[data-conv-menu]");
      if (menuBtn) {
        evt.preventDefault();
        evt.stopPropagation();
        var wrap = menuBtn.closest(".history-menu-wrap");
        var menu = wrap ? wrap.querySelector(".history-menu") : null;
        if (!menu) return;
        var willOpen = menu.hidden;
        closeHistoryMenus(willOpen ? menu : null);
        if (willOpen) {
          var histBox = menuBtn.closest(".sidebar-history");
          var btnRect = menuBtn.getBoundingClientRect();
          var boxBottom = histBox ? histBox.getBoundingClientRect().bottom : window.innerHeight;
          menu.classList.toggle("open-up", btnRect.bottom + 135 > boxBottom);
        }
        menu.hidden = !willOpen;
        menuBtn.setAttribute("aria-expanded", willOpen ? "true" : "false");
        return;
      }
      var renameBtn = evt.target.closest("[data-conv-rename]");
      if (renameBtn) {
        evt.preventDefault();
        closeHistoryMenus(null);
        var cid = renameBtn.getAttribute("data-conv-rename");
        var curTitle = renameBtn.getAttribute("data-conv-title") || "";
        uiModal({
          mode: "prompt",
          title: isRU() ? "Переименовать чат" : "Rename chat",
          message: isRU() ? "Введите новое название:" : "Enter a new chat title:",
          value: curTitle,
          okText: isRU() ? "Сохранить" : "Save",
        }).then(function (nextTitle) {
          if (!nextTitle || !nextTitle.trim() || nextTitle.trim() === curTitle) return;
          var body = new URLSearchParams();
          body.set("title", nextTitle.trim());
          body.set("csrf_token", csrfToken());
          fetch("/conversations/" + encodeURIComponent(cid) + "/rename", {
            method: "POST",
            headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
            body: body.toString(),
            credentials: "same-origin",
          }).then(function (r) {
            if (!r.ok) throw new Error("HTTP " + r.status);
            var hLink = document.querySelector('.history-item[href*="conv=' + encodeURIComponent(cid) + '"] .history-title');
            if (hLink) hLink.textContent = nextTitle.trim();
            closeHistoryMenus(null);
            uiToast(isRU() ? "Переименовано" : "Renamed", "success");
          }).catch(function (err) {
            uiToast((isRU() ? "Не удалось переименовать: " : "Rename failed: ") + err.message, "error");
          });
        });
        return;
      }
      if (!evt.target.closest(".history-menu-wrap")) {
        closeHistoryMenus(null);
      }
    });
    document.addEventListener("keydown", function (evt) {
      if (evt.key === "Escape") closeHistoryMenus(null);
    });
  })();

  // Settings section tabs with URL hash persistence
  (function initSettingsTabs() {
    var tabs = document.querySelectorAll("[data-settings-tab]");
    var panels = document.querySelectorAll("[data-settings-panel]");
    if (!tabs.length || !panels.length) return;
    function activate(name) {
      var found = false;
      panels.forEach(function (p) {
        var match = p.getAttribute("data-settings-panel") === name;
        p.hidden = !match;
        if (match) found = true;
      });
      if (!found) return;
      tabs.forEach(function (t) {
        var active = t.getAttribute("data-settings-tab") === name;
        t.classList.toggle("active", active);
        t.setAttribute("aria-selected", active ? "true" : "false");
      });
    }
    var initial = (window.location.hash || "").replace(/^#/, "");
    if (initial === "capabilities" || initial === "appearance") initial = "interface";
    if (initial === "budget") initial = "system";
    if (initial === "providers") initial = "models";
    if (initial && document.querySelector('[data-settings-panel="' + initial + '"]')) {
      activate(initial);
    }
    tabs.forEach(function (t) {
      t.addEventListener("click", function () {
        var name = t.getAttribute("data-settings-tab");
        activate(name);
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, "", "#" + name);
        }
      });
    });
  })();

  // Projects server-side Folder Explorer modal
  (function initProjectDirBrowser() {
    var openBtn = document.getElementById("akes-browse-dir-btn");
    var modal = document.getElementById("akes-dir-modal");
    var pathInput = document.getElementById("akes-project-path");
    var nameInput = document.getElementById("akes-project-name");
    if (!openBtn || !modal) return;

    var rootsEl = document.getElementById("akes-dir-roots");
    var currentEl = document.getElementById("akes-dir-current");
    var listEl = document.getElementById("akes-dir-list");
    var statusEl = document.getElementById("akes-dir-status");
    var upBtn = document.getElementById("akes-dir-up");
    var selectCurBtn = document.getElementById("akes-dir-select-current");
    var currentPath = "";
    var parentPath = "";

    function closeModal() {
      modal.hidden = true;
      modal.setAttribute("aria-hidden", "true");
    }

    function pickFolder(folderPath) {
      if (pathInput) pathInput.value = folderPath;
      if (nameInput && !nameInput.value.trim()) {
        var parts = folderPath.replace(/\/+$/, "").split("/");
        nameInput.value = parts[parts.length - 1] || "project";
      }
      closeModal();
    }

    function loadDir(targetPath) {
      if (statusEl) statusEl.textContent = "Загрузка...";
      var url = "/api/fs/browse" + (targetPath ? ("?path=" + encodeURIComponent(targetPath)) : "");
      fetch(url, { credentials: "same-origin" })
        .then(function (r) { if (!r.ok) return r.text().then(function (t) { throw new Error(t); }); return r.json(); })
        .then(function (data) {
          currentPath = data.current || "";
          parentPath = data.parent || "";
          if (currentEl) currentEl.textContent = currentPath;
          if (upBtn) upBtn.disabled = !parentPath;
          if (rootsEl) {
            rootsEl.innerHTML = "";
            (data.roots || []).forEach(function (rt) {
              var b = document.createElement("button");
              b.type = "button";
              b.className = "btn btn-sm";
              b.textContent = rt.label;
              b.title = rt.path;
              b.addEventListener("click", function () { loadDir(rt.path); });
              rootsEl.appendChild(b);
            });
          }
          if (listEl) {
            listEl.innerHTML = "";
            var entries = data.entries || [];
            if (!entries.length) {
              var empty = document.createElement("div");
              empty.className = "muted";
              empty.style.padding = "1rem";
              empty.style.textAlign = "center";
              empty.textContent = "Нет подпапок";
              listEl.appendChild(empty);
            }
            entries.forEach(function (ent) {
              var row = document.createElement("div");
              row.className = "dir-row";
              var navBtn = document.createElement("button");
              navBtn.type = "button";
              navBtn.className = "dir-row-btn";
              navBtn.innerHTML = '<span>' + (ent.is_git ? '📦' : '📁') + '</span><span class="dir-row-name"></span>' + (ent.is_git ? '<span class="badge badge-ok">git</span>' : '');
              navBtn.querySelector(".dir-row-name").textContent = ent.name;
              navBtn.addEventListener("click", function () { loadDir(ent.path); });
              var chooseBtn = document.createElement("button");
              chooseBtn.type = "button";
              chooseBtn.className = "btn btn-sm";
              chooseBtn.textContent = "Выбрать";
              chooseBtn.addEventListener("click", function () { pickFolder(ent.path); });
              row.appendChild(navBtn);
              row.appendChild(chooseBtn);
              listEl.appendChild(row);
            });
          }
          if (statusEl) statusEl.textContent = "";
        })
        .catch(function (err) {
          if (statusEl) statusEl.textContent = "Ошибка: " + err.message;
        });
    }

    openBtn.addEventListener("click", function () {
      modal.hidden = false;
      modal.setAttribute("aria-hidden", "false");
      loadDir(pathInput && pathInput.value.trim() ? pathInput.value.trim() : "");
    });
    if (upBtn) upBtn.addEventListener("click", function () { if (parentPath) loadDir(parentPath); });
    if (selectCurBtn) selectCurBtn.addEventListener("click", function () { if (currentPath) pickFolder(currentPath); });
    modal.querySelectorAll("[data-dir-close]").forEach(function (el) {
      el.addEventListener("click", closeModal);
    });
    document.addEventListener("keydown", function (evt) {
      if (evt.key === "Escape" && !modal.hidden) closeModal();
    });
  })();

  // Chat streaming, attachments, and voice recording
  var chatForm = document.getElementById("akes-chat-form");
  if (!chatForm) return;

  var convId = chatForm.getAttribute("data-conv-id") || "";
  var msgInput = document.getElementById("akes-chat-input");
  var msgList = document.getElementById("akes-messages");
  var sendBtn = document.getElementById("akes-send-btn");
  var stopBtn = document.getElementById("akes-stop-btn");
  var attInput = document.getElementById("akes-file-input");
  var attHidden = document.getElementById("akes-attachment-ids");
  var attBadges = document.getElementById("akes-attachment-badges");
  var voiceBtn = document.getElementById("akes-voice-btn");
  var voiceRetryBtn = document.getElementById("akes-voice-retry-btn");
  var streamSource = null;
  var activePostAbort = null;
  var activeTypingCleanup = null;
  var lastTurnFinishedAt = 0;
  var lastAudioBlob = null;
  var lastAudioName = "voice.webm";

  if (msgList) msgList.scrollTop = msgList.scrollHeight;

  function pickAudioMimeType() {
    if (typeof MediaRecorder === "undefined" || !MediaRecorder.isTypeSupported) return "";
    var candidates = [
      "audio/webm;codecs=opus",
      "audio/webm",
      "audio/mp4;codecs=mp4a.40.2",
      "audio/mp4",
      "audio/ogg;codecs=opus"
    ];
    for (var i = 0; i < candidates.length; i++) {
      if (MediaRecorder.isTypeSupported(candidates[i])) return candidates[i];
    }
    return "";
  }

  function audioFilenameForMime(mime) {
    var m = (mime || "").toLowerCase();
    if (m.indexOf("mp4") !== -1 || m.indexOf("m4a") !== -1 || m.indexOf("aac") !== -1) return "voice.m4a";
    if (m.indexOf("ogg") !== -1) return "voice.ogg";
    if (m.indexOf("wav") !== -1) return "voice.wav";
    if (m.indexOf("mpeg") !== -1 || m.indexOf("mp3") !== -1) return "voice.mp3";
    return "voice.webm";
  }

  var asrAbortCtrl = null;
  function sendAudioForTranscription(blob, fname) {
    if (asrAbortCtrl) asrAbortCtrl.abort();
    asrAbortCtrl = new AbortController();
    var fd = new FormData();
    fd.append("audio", blob, fname);
    fd.append("normalize", "1");
    var projSel = document.querySelector('form[action*="/project"] select[name="project_id"]');
    if (projSel && projSel.value) fd.append("project_id", projSel.value);

    fetch("/api/speech/transcribe", {
      method: "POST",
      headers: { "X-CSRF-Token": csrfToken() },
      body: fd,
      credentials: "same-origin",
      signal: asrAbortCtrl.signal,
    })
      .then(function (r) { if (!r.ok) return r.text().then(function (t) { throw new Error(t); }); return r.json(); })
      .then(function (res) {
        lastAudioBlob = null;
        if (voiceRetryBtn) voiceRetryBtn.hidden = true;
        if (res.text) {
          msgInput.value = (msgInput.value ? msgInput.value + " " : "") + res.text;
          if (res.raw_text && res.raw_text !== res.text) {
            msgInput.title = "Raw ASR: " + res.raw_text;
          }
          msgInput.focus();
        }
      })
      .catch(function (err) {
        if (err && err.name === "AbortError") return;
        if (voiceRetryBtn) voiceRetryBtn.hidden = false;
        uiToast("ASR error (recording preserved for retry): " + err.message, "error");
      });
  }

  if (voiceRetryBtn) {
    voiceRetryBtn.addEventListener("click", function () {
      if (lastAudioBlob) sendAudioForTranscription(lastAudioBlob, lastAudioName);
    });
  }

  var pendingAttachments = [];

  function syncAttachmentUI() {
    if (attHidden) {
      attHidden.value = pendingAttachments.map(function (a) { return a.id; }).join(",");
    }
    if (!attBadges) return;
    attBadges.innerHTML = "";
    pendingAttachments.forEach(function (att, idx) {
      var chip = document.createElement("span");
      chip.className = "att-chip";
      if (att.kind === "image") {
        var img = document.createElement("img");
        img.src = "/attachments/" + encodeURIComponent(att.id);
        img.alt = att.safe_name || "image";
        chip.appendChild(img);
      }
      var lbl = document.createElement("span");
      lbl.textContent = att.safe_name || att.id;
      chip.appendChild(lbl);
      var del = document.createElement("button");
      del.type = "button";
      del.className = "att-chip-del";
      del.textContent = "×";
      del.title = "Убрать";
      del.addEventListener("click", function () {
        pendingAttachments.splice(idx, 1);
        syncAttachmentUI();
      });
      chip.appendChild(del);
      attBadges.appendChild(chip);
    });
  }

  function uploadFiles(files) {
    if (!files || files.length === 0) return;
    Array.from(files).forEach(function (file) {
      var fd = new FormData();
      fd.append("file", file);
      if (convId) fd.append("conversation_id", convId);
      fetch("/api/attachments", {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken() },
        body: fd,
        credentials: "same-origin",
      })
        .then(function (r) { if (!r.ok) return r.text().then(function (t) { throw new Error(t || "upload failed"); }); return r.json(); })
        .then(function (att) {
          pendingAttachments.push(att);
          syncAttachmentUI();
        })
        .catch(function (err) { uiToast((isRU() ? "Ошибка загрузки файла: " : "Upload error: ") + err.message, "error"); });
    });
  }

  if (attInput) {
    attInput.addEventListener("change", function () {
      uploadFiles(attInput.files);
      attInput.value = "";
    });
  }

  var composerBox = chatForm.querySelector(".composer-box");
  if (composerBox) {
    ["dragenter", "dragover"].forEach(function (evName) {
      composerBox.addEventListener(evName, function (e) {
        e.preventDefault();
        e.stopPropagation();
        composerBox.classList.add("drag-over");
      });
    });
    ["dragleave", "drop"].forEach(function (evName) {
      composerBox.addEventListener(evName, function (e) {
        e.preventDefault();
        e.stopPropagation();
        composerBox.classList.remove("drag-over");
      });
    });
    composerBox.addEventListener("drop", function (e) {
      if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length > 0) {
        uploadFiles(e.dataTransfer.files);
      }
    });
  }

  if (msgInput) {
    msgInput.addEventListener("paste", function (e) {
      if (e.clipboardData && e.clipboardData.files && e.clipboardData.files.length > 0) {
        uploadFiles(e.clipboardData.files);
      }
    });
  }

  // Image lightbox modal & mini annotation editor
  var imgModal = document.getElementById("akes-img-modal");
  var imgPreview = document.getElementById("akes-img-preview");
  var imgCanvas = document.getElementById("akes-img-canvas");
  var imgEditToggle = document.getElementById("akes-img-edit-toggle");
  var imgToolsBar = document.getElementById("akes-img-tools");
  var imgAttachBtn = document.getElementById("akes-img-attach");
  var imgDownload = document.getElementById("akes-img-download");
  var imgUndoBtn = document.getElementById("akes-img-undo");
  var imgClearBtn = document.getElementById("akes-img-clear");

  if (imgModal && imgPreview && imgCanvas) {
    var drawTool = "pen";
    var drawColor = "#ef4444";
    var editing = false;
    var baseImg = null;
    var strokes = [];
    var currentStroke = null;

    function redrawCanvas() {
      if (!baseImg) return;
      var ctx = imgCanvas.getContext("2d");
      ctx.clearRect(0, 0, imgCanvas.width, imgCanvas.height);
      ctx.drawImage(baseImg, 0, 0, imgCanvas.width, imgCanvas.height);
      var all = currentStroke ? strokes.concat([currentStroke]) : strokes;
      all.forEach(function (st) {
        ctx.strokeStyle = st.color;
        ctx.lineWidth = Math.max(3, Math.round(imgCanvas.width / 220));
        ctx.lineCap = "round";
        ctx.lineJoin = "round";
        if (st.tool === "pen" && st.pts.length > 0) {
          ctx.beginPath();
          ctx.moveTo(st.pts[0].x, st.pts[0].y);
          for (var i = 1; i < st.pts.length; i++) ctx.lineTo(st.pts[i].x, st.pts[i].y);
          ctx.stroke();
        } else if (st.tool === "rect" && st.pts.length >= 2) {
          var p0 = st.pts[0], p1 = st.pts[st.pts.length - 1];
          ctx.strokeRect(p0.x, p0.y, p1.x - p0.x, p1.y - p0.y);
        } else if (st.tool === "arrow" && st.pts.length >= 2) {
          var a0 = st.pts[0], a1 = st.pts[st.pts.length - 1];
          var head = Math.max(12, ctx.lineWidth * 3.5);
          var ang = Math.atan2(a1.y - a0.y, a1.x - a0.x);
          ctx.beginPath();
          ctx.moveTo(a0.x, a0.y);
          ctx.lineTo(a1.x, a1.y);
          ctx.lineTo(a1.x - head * Math.cos(ang - Math.PI / 6), a1.y - head * Math.sin(ang - Math.PI / 6));
          ctx.moveTo(a1.x, a1.y);
          ctx.lineTo(a1.x - head * Math.cos(ang + Math.PI / 6), a1.y - head * Math.sin(ang + Math.PI / 6));
          ctx.stroke();
        }
      });
    }

    function setEditMode(on) {
      editing = on;
      imgToolsBar.hidden = !on;
      imgAttachBtn.hidden = !on;
      imgCanvas.hidden = !on;
      imgPreview.hidden = on;
      imgEditToggle.textContent = on ? "Готово (просмотр)" : "✎ Выделить / Редактировать";
      if (on && baseImg) {
        imgCanvas.width = baseImg.naturalWidth || baseImg.width || 800;
        imgCanvas.height = baseImg.naturalHeight || baseImg.height || 600;
        redrawCanvas();
      }
    }

    function openImageModal(src) {
      strokes = [];
      currentStroke = null;
      imgPreview.src = src;
      if (imgDownload) imgDownload.href = src;
      baseImg = new Image();
      baseImg.crossOrigin = "anonymous";
      baseImg.onload = function () {
        if (editing) setEditMode(true);
      };
      baseImg.src = src;
      setEditMode(false);
      imgModal.hidden = false;
      imgModal.setAttribute("aria-hidden", "false");
    }

    function closeImageModal() {
      imgModal.hidden = true;
      imgModal.setAttribute("aria-hidden", "true");
      setEditMode(false);
    }

    document.addEventListener("click", function (e) {
      var attImg = e.target.closest(".msg-att-img, .att-chip img");
      if (attImg) {
        e.preventDefault();
        openImageModal(attImg.getAttribute("src"));
        return;
      }
      if (e.target.closest("[data-modal-close]")) {
        closeImageModal();
      }
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && !imgModal.hidden) closeImageModal();
    });

    imgEditToggle.addEventListener("click", function () {
      setEditMode(!editing);
    });

    imgModal.querySelectorAll("[data-draw-tool]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        drawTool = btn.getAttribute("data-draw-tool");
        imgModal.querySelectorAll("[data-draw-tool]").forEach(function (b) { b.classList.remove("active"); });
        btn.classList.add("active");
      });
    });

    imgModal.querySelectorAll("[data-draw-color]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        drawColor = btn.getAttribute("data-draw-color");
        imgModal.querySelectorAll("[data-draw-color]").forEach(function (b) { b.classList.remove("active"); });
        btn.classList.add("active");
      });
    });

    imgUndoBtn.addEventListener("click", function () {
      strokes.pop();
      redrawCanvas();
    });
    imgClearBtn.addEventListener("click", function () {
      strokes = [];
      redrawCanvas();
    });

    function canvasPt(e) {
      var rect = imgCanvas.getBoundingClientRect();
      return {
        x: (e.clientX - rect.left) * (imgCanvas.width / rect.width),
        y: (e.clientY - rect.top) * (imgCanvas.height / rect.height),
      };
    }

    imgCanvas.addEventListener("pointerdown", function (e) {
      imgCanvas.setPointerCapture(e.pointerId);
      currentStroke = { tool: drawTool, color: drawColor, pts: [canvasPt(e)] };
      redrawCanvas();
    });
    imgCanvas.addEventListener("pointermove", function (e) {
      if (!currentStroke) return;
      var pt = canvasPt(e);
      if (currentStroke.tool === "pen") {
        currentStroke.pts.push(pt);
      } else {
        currentStroke.pts = [currentStroke.pts[0], pt];
      }
      redrawCanvas();
    });
    function finishStroke() {
      if (!currentStroke) return;
      strokes.push(currentStroke);
      currentStroke = null;
      redrawCanvas();
    }
    imgCanvas.addEventListener("pointerup", finishStroke);
    imgCanvas.addEventListener("pointercancel", finishStroke);

    imgAttachBtn.addEventListener("click", function () {
      imgAttachBtn.disabled = true;
      imgCanvas.toBlob(function (blob) {
        if (!blob) { imgAttachBtn.disabled = false; return; }
        var file = new File([blob], "annotated-" + Date.now() + ".png", { type: "image/png" });
        uploadFiles([file]);
        imgAttachBtn.disabled = false;
        closeImageModal();
      }, "image/png");
    });
  }

  // Voice recording via MediaRecorder -> /api/speech/transcribe (populates text field for review)
  var mediaRec = null;
  var audioChunks = [];
  if (voiceBtn) {
    voiceBtn.addEventListener("click", function () {
      if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
        uiToast("Microphone access requires HTTPS (or localhost) and browser MediaDevices support.", "error");
        return;
      }
      if (mediaRec && mediaRec.state === "recording") {
        mediaRec.stop();
        return;
      }
      var maxRecTimer = null;
      navigator.mediaDevices.getUserMedia({ audio: true }).then(function (stream) {
        audioChunks = [];
        var recMime = pickAudioMimeType();
        mediaRec = recMime ? new MediaRecorder(stream, { mimeType: recMime }) : new MediaRecorder(stream);
        voiceBtn.classList.add("btn-recording");
        mediaRec.ondataavailable = function (e) { if (e.data.size > 0) audioChunks.push(e.data); };
        mediaRec.onstop = function () {
          if (maxRecTimer) { clearTimeout(maxRecTimer); maxRecTimer = null; }
          voiceBtn.classList.remove("btn-recording");
          stream.getTracks().forEach(function (t) { t.stop(); });
          var mime = mediaRec.mimeType || recMime || "audio/webm";
          lastAudioBlob = new Blob(audioChunks, { type: mime });
          lastAudioName = audioFilenameForMime(mime);
          sendAudioForTranscription(lastAudioBlob, lastAudioName);
        };
        mediaRec.start();
        maxRecTimer = setTimeout(function () {
          if (mediaRec && mediaRec.state === "recording") mediaRec.stop();
        }, 300000);
      }).catch(function (err) {
        uiToast("Microphone access denied or unavailable: " + err.message, "error");
      });
    });
  }

  function createTypingIndicator(label) {
    var el = document.createElement("div");
    el.className = "typing-indicator";
    el.innerHTML = '<span class="typing-dots"><span></span><span></span><span></span></span><span class="typing-label">' + escapeHTML(label || "Думает...") + "</span>";
    return el;
  }

  function formatDurationCompact(ms) {
    var secs = Math.max(1, Math.round(ms / 1000));
    var isRu = document.documentElement.lang === "ru";
    if (secs < 60) return secs + (isRu ? "с" : "s");
    var mins = Math.floor(secs / 60);
    var rem = secs % 60;
    return mins + (isRu ? "м " : "m ") + rem + (isRu ? "с" : "s");
  }
  document.querySelectorAll(".msg-duration[data-duration-ms]").forEach(function (el) {
    var ms = Number(el.getAttribute("data-duration-ms"));
    if (ms > 0) el.textContent = formatDurationCompact(ms);
  });

  function appendMsgActions(msgEl, role, msgId, durationMs) {
    if (!msgEl || !msgId || msgEl.querySelector(".msg-actions")) return;
    msgEl.setAttribute("data-msg-id", msgId);
    msgEl.setAttribute("data-role", role);
    var bar = document.createElement("div");
    bar.className = "msg-actions";
    var ru = isRU();
    if (role === "user") {
      bar.innerHTML =
        '<button type="button" class="msg-act-btn" data-msg-edit="' + escapeHTML(msgId) + '" title="' + (ru ? "Редактировать" : "Edit") + '" aria-label="' + (ru ? "Редактировать" : "Edit") + '">' + ICON_EDIT + '</button>' +
        '<button type="button" class="msg-act-btn" data-msg-retry="' + escapeHTML(msgId) + '" title="' + (ru ? "Повторить запрос" : "Retry") + '" aria-label="' + (ru ? "Повторить запрос" : "Retry") + '">' + ICON_RETRY + '</button>' +
        '<button type="button" class="msg-act-btn" data-msg-copy="' + escapeHTML(msgId) + '" title="' + (ru ? "Копировать" : "Copy") + '" aria-label="' + (ru ? "Копировать" : "Copy") + '">' + ICON_COPY + '</button>' +
        '<button type="button" class="msg-act-btn msg-act-del" data-msg-delete="' + escapeHTML(msgId) + '" title="' + (ru ? "Откатить (удалить отсюда)" : "Rollback (delete from here)") + '" aria-label="' + (ru ? "Откатить" : "Rollback") + '">' + ICON_DEL + '</button>';
    } else {
      bar.innerHTML =
        '<button type="button" class="msg-act-btn" data-msg-retry="' + escapeHTML(msgId) + '" title="' + (ru ? "Перегенерировать ответ" : "Regenerate response") + '" aria-label="' + (ru ? "Перегенерировать ответ" : "Regenerate response") + '">' + ICON_RETRY + '</button>' +
        '<button type="button" class="msg-act-btn" data-msg-copy="' + escapeHTML(msgId) + '" title="' + (ru ? "Копировать" : "Copy") + '" aria-label="' + (ru ? "Копировать" : "Copy") + '">' + ICON_COPY + '</button>' +
        '<button type="button" class="msg-act-btn msg-act-del" data-msg-delete="' + escapeHTML(msgId) + '" title="' + (ru ? "Откатить (удалить отсюда)" : "Rollback (delete from here)") + '" aria-label="' + (ru ? "Откатить" : "Rollback") + '">' + ICON_DEL + '</button>';
      if (durationMs > 0) {
        var dur = document.createElement("span");
        dur.className = "msg-duration";
        dur.textContent = formatDurationCompact(durationMs);
        bar.appendChild(dur);
      }
    }
    msgEl.appendChild(bar);
  }

  function createApprovalCard(act) {
    var aid = act.action_id || act.id;
    if (!aid) return null;
    if (document.querySelector('.approval-card[data-action-id="' + aid + '"]')) return null;
    var card = document.createElement("div");
    card.className = "card approval-card";
    card.setAttribute("data-action-id", aid);

    var header = document.createElement("div");
    header.className = "approval-header";
    var badge = document.createElement("span");
    badge.className = "badge";
    badge.style.fontWeight = "600";
    badge.style.color = "var(--warning)";
    badge.textContent = isRU() ? "⚠️ Требуется подтверждение" : "⚠️ Approval Required";
    var risk = document.createElement("span");
    risk.className = "muted";
    risk.style.fontSize = "0.8rem";
    risk.textContent = (isRU() ? "риск: " : "risk: ") + (act.risk || "medium");
    header.appendChild(badge);
    header.appendChild(risk);
    card.appendChild(header);

    var cmdWrap = document.createElement("div");
    cmdWrap.className = "approval-cmd";
    var pre = document.createElement("pre");
    var code = document.createElement("code");
    var fullCmd = act.command || "";
    if (Array.isArray(act.args) && act.args.length) fullCmd += " " + act.args.join(" ");
    code.textContent = fullCmd;
    pre.appendChild(code);
    cmdWrap.appendChild(pre);
    card.appendChild(cmdWrap);

    if (act.reason) {
      var rDiv = document.createElement("div");
      rDiv.className = "approval-reason";
      rDiv.style.fontSize = "0.85rem";
      rDiv.style.marginTop = "0.35rem";
      rDiv.innerHTML = "<strong>" + (isRU() ? "Причина:" : "Reason:") + "</strong> " + escapeHTML(act.reason);
      card.appendChild(rDiv);
    }
    if (act.risks) {
      var kDiv = document.createElement("div");
      kDiv.className = "approval-risks muted";
      kDiv.style.fontSize = "0.8rem";
      kDiv.style.marginTop = "0.25rem";
      kDiv.textContent = act.risks;
      card.appendChild(kDiv);
    }

    var btnRow = document.createElement("div");
    btnRow.className = "toolbar-row approval-actions-row";
    btnRow.style.marginTop = "0.6rem";
    btnRow.style.gap = "0.5rem";

    var okBtn = document.createElement("button");
    okBtn.type = "button";
    okBtn.className = "btn btn-primary btn-sm approval-btn-ok";
    okBtn.setAttribute("data-action-id", aid);
    okBtn.textContent = isRU() ? "Разрешить и выполнить" : "Approve & Run";

    var noBtn = document.createElement("button");
    noBtn.type = "button";
    noBtn.className = "btn btn-sm approval-btn-no";
    noBtn.setAttribute("data-action-id", aid);
    noBtn.textContent = isRU() ? "Отклонить" : "Reject";

    btnRow.appendChild(okBtn);
    btnRow.appendChild(noBtn);
    card.appendChild(btnRow);
    return card;
  }

  document.addEventListener("click", function (evt) {
    var okBtn = evt.target.closest(".approval-btn-ok");
    var noBtn = evt.target.closest(".approval-btn-no");
    if (!okBtn && !noBtn) return;
    var isOk = !!okBtn;
    var btn = okBtn || noBtn;
    var aid = btn.getAttribute("data-action-id");
    if (!aid) return;
    var card = btn.closest(".approval-card");
    var row = card ? card.querySelector(".approval-actions-row") : null;
    var btns = card ? card.querySelectorAll("button") : [btn];
    btns.forEach(function (b) { b.disabled = true; });
    var ep = isOk ? "approve" : "reject";
    fetch("/api/terminal/actions/" + encodeURIComponent(aid) + "/" + ep, {
      method: "POST",
      headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() },
      credentials: "same-origin"
    }).then(function (r) {
      return r.json().then(function (d) {
        if (!r.ok) throw new Error(d.error || ("HTTP " + r.status));
        return d;
      });
    }).then(function (d) {
      if (row) row.remove();
      var resBox = document.createElement("pre");
      resBox.className = "approval-res-box";
      resBox.style.marginTop = "0.5rem";
      resBox.style.fontSize = "0.8rem";
      if (isOk) {
        resBox.textContent = (isRU() ? "Команда выполнена (код " : "Command executed (exit ") + d.exit_code + "):\n" + (d.output || "(нет вывода)");
        uiToast(isRU() ? "Команда выполнена" : "Command executed", "success");
      } else {
        resBox.textContent = isRU() ? "Отклонено пользователем." : "Rejected by user.";
        uiToast(isRU() ? "Команда отклонена" : "Command rejected", "info");
      }
      if (card) card.appendChild(resBox);
      setTimeout(function () {
        var convId = chatForm ? chatForm.getAttribute("data-conv-id") : null;
        if (convId && window.location.search.indexOf("conv=") >= 0) {
          window.location.reload();
        }
      }, 700);
    }).catch(function (err) {
      btns.forEach(function (b) { b.disabled = false; });
      uiToast(err.message, "error");
    });
  });

  function attachStream(aDiv, aBody, reloadOnIdle, uDiv, startedAt) {
    if (!convId || !window.EventSource) return;
    if (streamSource) streamSource.close();

    var accumulated = "";
    var thinkingText = "";
    var thinkStartedAt = 0;
    var waitStartedAt = startedAt || Date.now();
    var thinkCollapsed = false;
    var finished = false;

    var ru = isRU();
    var secUnit = ru ? "с" : "s";
    var msUnit = ru ? "мс" : "ms";
    var stepsLabel = ru ? "⚙ Шаги агента" : "⚙ Agent steps";
    var typingEl = createTypingIndicator(ru ? "Ожидание ответа..." : "Waiting for response...");
    var typingLabel = typingEl.querySelector(".typing-label");
    var waitTimer = setInterval(function () {
      if (finished || accumulated) return;
      var secs = Math.max(1, Math.round((Date.now() - waitStartedAt) / 1000));
      if (thinkingText) {
        typingLabel.textContent = (ru ? "Размышляет... (" : "Thinking... (") + secs + secUnit + ")";
      } else if (secs >= 15) {
        typingLabel.textContent = ru
          ? ("Модель долго отвечает (" + secs + "с) — можно остановить")
          : ("Model is taking a while (" + secs + "s) — you can stop");
      } else {
        typingLabel.textContent = (ru ? "Ожидание ответа... (" : "Waiting for response... (") + secs + secUnit + ")";
      }
    }, 1000);

    var thinkEl = document.createElement("details");
    thinkEl.className = "thinking-block";
    thinkEl.open = false;
    thinkEl.hidden = true;
    thinkEl.innerHTML = '<summary>' + (ru ? "Размышляет..." : "Thinking...") + '</summary><div class="thinking-content"></div>';
    var thinkSummary = thinkEl.querySelector("summary");
    var thinkContent = thinkEl.querySelector(".thinking-content");

    var toolAcc = document.createElement("details");
    toolAcc.className = "tool-accordion";
    toolAcc.hidden = true;
    toolAcc.innerHTML = '<summary>' + stepsLabel + '</summary><div class="tool-accordion-list"></div>';
    var toolSummary = toolAcc.querySelector("summary");
    var toolListEl = toolAcc.querySelector(".tool-accordion-list");
    var toolCount = 0;

    aBody.textContent = "";
    aDiv.insertBefore(thinkEl, aBody);
    aDiv.insertBefore(toolAcc, aBody);
    aDiv.insertBefore(typingEl, aBody);

    function cleanupUI() {
      lastTurnFinishedAt = Date.now();
      clearInterval(waitTimer);
      activeTypingCleanup = null;
      if (typingEl && typingEl.parentNode) typingEl.parentNode.removeChild(typingEl);
      aBody.classList.remove("streaming-cursor");
      sendBtn.disabled = false;
      sendBtn.hidden = false;
      if (stopBtn) stopBtn.hidden = true;
    }
    activeTypingCleanup = function () {
      finished = true;
      delete aDiv.dataset.liveTurn;
      cleanupUI();
      if (!accumulated && !thinkingText) {
        aBody.textContent = ru ? "Остановлено пользователем." : "Stopped by user.";
      }
    };

    streamSource = new EventSource("/api/conversations/" + convId + "/stream");
    streamSource.onmessage = function (e) {
      var ev = JSON.parse(e.data);
      if (ev.type === "user_saved" && ev.msg_id && uDiv) {
        appendMsgActions(uDiv, "user", ev.msg_id);
      } else if (ev.type === "thinking") {
        if (!thinkStartedAt) thinkStartedAt = Date.now();
        thinkEl.hidden = false;
        typingEl.querySelector(".typing-label").textContent = ru ? "Размышляет..." : "Thinking...";
        thinkingText += ev.content || "";
        thinkContent.textContent = thinkingText;
        thinkContent.scrollTop = thinkContent.scrollHeight;
        var secs = Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000));
        thinkSummary.textContent = (ru ? "Размышляет... (" : "Thinking... (") + secs + secUnit + ")";
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "delta") {
        if (typingEl && typingEl.parentNode) typingEl.parentNode.removeChild(typingEl);
        if (thinkingText && !thinkCollapsed) {
          thinkCollapsed = true;
          thinkEl.open = false;
          var totalSecs = Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000));
          thinkSummary.textContent = (ru ? "Мысли (" : "Thoughts (") + totalSecs + secUnit + ")";
        }
        aBody.classList.add("streaming-cursor");
        accumulated += ev.content || "";
        aBody.innerHTML = renderSafeMarkdown(accumulated);
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "replace") {
        accumulated = ev.content || "";
        aBody.innerHTML = accumulated ? renderSafeMarkdown(accumulated) : "";
        if (!accumulated) aBody.classList.remove("streaming-cursor");
      } else if (ev.type === "progress") {
        var stages = document.documentElement.lang === "ru" ? {
          vision: "Анализ изображения…", video_frame: "Анализ кадра…", document: "Обработка документа…",
          asr: "Распознавание речи…", rate_limit: "Ожидание лимита API…", answer: "Формирование ответа…",
          steer: "Применяет корректировку…"
        } : {
          vision: "Analyzing image…", video_frame: "Analyzing video frame…", document: "Processing document…",
          asr: "Transcribing audio…", rate_limit: "Waiting for API quota…", answer: "Generating response…",
          steer: "Applying steering…"
        };
        if (stages[ev.tool]) typingLabel.textContent = stages[ev.tool];
      } else if (ev.type === "activity_step") {
        toolAcc.hidden = false;
        var pDiv = document.createElement("div");
        pDiv.className = "tool-step tool-plan-step";
        pDiv.textContent = "💡 " + (ev.content || "");
        toolListEl.appendChild(pDiv);
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "approval_required") {
        toolAcc.hidden = false;
        var appr = ev.approval;
        if (!appr && ev.raw_payload) {
          try { appr = JSON.parse(ev.raw_payload); } catch (_) {}
        }
        if (appr) {
          var card = createApprovalCard(appr);
          if (card) aBody.parentNode.appendChild(card);
          msgList.scrollTop = msgList.scrollHeight;
        }
      } else if (ev.type === "tool_start") {
        toolAcc.hidden = false;
        toolCount++;
        toolSummary.textContent = stepsLabel + " (" + toolCount + ")";
        typingLabel.textContent = (ru ? "Выполняет: " : "Running: ") + ev.tool + "...";
        var tDiv = document.createElement("div");
        tDiv.className = "tool-step";
        tDiv.dataset.tool = ev.tool || "";
        tDiv.dataset.pending = "1";
        var argsShort = ev.args ? String(ev.args).replace(/\s+/g, " ").trim() : "";
        if (argsShort.length > 120) argsShort = argsShort.slice(0, 120) + "…";
        tDiv.textContent = "◌ " + ev.tool + (argsShort ? " · " + argsShort : "");
        toolListEl.appendChild(tDiv);
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "tool_result") {
        toolAcc.hidden = false;
        var pendingRow = null;
        var rows = toolListEl.querySelectorAll('.tool-step[data-pending="1"]');
        for (var ri = rows.length - 1; ri >= 0; ri--) {
          if (rows[ri].dataset.tool === (ev.tool || "")) { pendingRow = rows[ri]; break; }
        }
        var rDiv = pendingRow || document.createElement("div");
        rDiv.className = "tool-step";
        delete rDiv.dataset.pending;
        var resText = (ev.content || ev.error || "").replace(/\s+/g, " ").trim();
        if (resText.length > 160) resText = resText.slice(0, 160) + "…";
        var durStr = Number.isFinite(ev.duration_ms) ? " · " + ev.duration_ms + " " + msUnit : "";
        rDiv.textContent = (ev.ok ? "✓ " : "✕ ") + ev.tool + durStr + (resText ? " — " + resText : "");
        if (!pendingRow) toolListEl.appendChild(rDiv);
        toolSummary.textContent = stepsLabel + " (" + toolCount + ")";
        var appr = ev.approval;
        if (!appr && ev.tool === "terminal_request" && ev.ok && ev.content) {
          try {
            var act = JSON.parse(ev.content);
            if (act && act.status === "awaiting_user_approval") appr = act;
          } catch (_) {}
        }
        if (appr) {
          var card = createApprovalCard(appr);
          if (card) aBody.parentNode.appendChild(card);
        }
        msgList.scrollTop = msgList.scrollHeight;
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "tool_output") {
        toolAcc.hidden = false;
        var oDiv = document.createElement("div");
        oDiv.className = "tool-step tool-output";
        oDiv.textContent = ev.tool + (ru ? " · вывод: " : " · output: ") + (ev.content || "");
        toolListEl.appendChild(oDiv);
        msgList.scrollTop = msgList.scrollHeight;
      } else if (ev.type === "done") {
        finished = true;
        lastTurnFinishedAt = Date.now();
        delete aDiv.dataset.liveTurn;
        if (reloadOnIdle) {
          streamSource.close();
          cleanupUI();
          window.location.reload();
          return;
        }
        if (ev.msg_id && msgList.querySelector('.msg-assistant[data-msg-id="' + CSS.escape(ev.msg_id) + '"]:not([data-live-turn="1"])')) {
          aDiv.remove();
          streamSource.close();
          cleanupUI();
          return;
        }
        if (ev.content && !accumulated) aBody.innerHTML = renderSafeMarkdown(ev.content);
        if (!accumulated && !ev.content && !aBody.textContent.trim()) {
          aDiv.remove();
          streamSource.close();
          cleanupUI();
          return;
        }
        if (thinkingText && !thinkCollapsed) {
          thinkEl.open = false;
          var doneSecs = Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000));
          thinkSummary.textContent = (ru ? "Мысли (" : "Thoughts (") + doneSecs + secUnit + ")";
        }
        appendMsgActions(aDiv, "assistant", ev.msg_id || "live", Date.now() - waitStartedAt);
        streamSource.close();
        cleanupUI();
      } else if (ev.type === "idle") {
        if (reloadOnIdle) {
          finished = true;
          streamSource.close();
          window.location.reload();
        }
      } else if (ev.type === "error") {
        finished = true;
        delete aDiv.dataset.liveTurn;
        aBody.textContent = (ru ? "Ошибка: " : "Error: ") + (ev.error || "unknown");
        streamSource.close();
        cleanupUI();
      }
    };
    streamSource.onerror = function () {
      if (finished) return;
      delete aDiv.dataset.liveTurn;
      streamSource.close();
      cleanupUI();
      if (!accumulated && !thinkingText) {
        if (reloadOnIdle) {
          window.location.reload();
        } else {
          aBody.textContent = "Поток прерван. Обновите страницу или попробуйте снова.";
        }
      }
    };
  }

  function activeModelLabel() {
    var m = document.getElementById("akes-chat-model");
    return (m && m.value) ? m.value : "AKES";
  }

  if (chatForm.getAttribute("data-running") === "1" && window.EventSource) {
    var reconnDiv = document.createElement("div");
    reconnDiv.className = "msg msg-assistant";
    reconnDiv.dataset.liveTurn = "1";
    reconnDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
    reconnDiv.querySelector(".msg-role").textContent = activeModelLabel();
    msgList.appendChild(reconnDiv);
    attachStream(reconnDiv, reconnDiv.querySelector(".msg-body"), true);
  }

  if (stopBtn) {
    stopBtn.addEventListener("click", function () {
      if (!convId) return;
      if (activePostAbort) { activePostAbort.abort(); activePostAbort = null; }
      fetch("/api/conversations/" + convId + "/stop", {
        method: "POST",
        headers: { "X-CSRF-Token": csrfToken() },
        credentials: "same-origin",
      }).finally(function () {
        if (streamSource) streamSource.close();
        if (activeTypingCleanup) activeTypingCleanup();
        stopBtn.hidden = true;
        sendBtn.disabled = false;
        sendBtn.hidden = false;
      });
    });
  }

  document.querySelectorAll("[data-pipeline-mode]").forEach(function (select) {
    var saved = select.value;
    select.addEventListener("change", async function () {
      var form = select.closest("form");
      var token = form && form.querySelector('[name="csrf_token"]');
      var body = new URLSearchParams({ mode: select.value, csrf_token: token ? token.value : "" });
      select.disabled = true;
      try {
        var response = await fetch(select.dataset.pipelineMode, {
          method: "POST", headers: { Accept: "application/json" }, body: body
        });
        if (!response.ok) throw new Error("Could not save pipeline mode");
        saved = select.value;
      } catch (error) {
        select.value = saved;
        uiToast(isRU() ? "Не удалось сохранить настройки обработки" : error.message, "error");
      } finally {
        select.disabled = false;
      }
    });
  });

  document.querySelectorAll("[data-tool-toggle]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var group = btn.getAttribute("data-tool-toggle");
      var nextOn = !btn.classList.contains("active");
      var body = new URLSearchParams();
      body.set("group", group);
      body.set("enabled", nextOn ? "1" : "0");
      body.set("csrf_token", csrfToken());
      fetch("/api/tools/toggle", {
        method: "POST",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
        body: body.toString(),
        credentials: "same-origin",
      }).then(function (r) {
        if (!r.ok) throw new Error("HTTP " + r.status);
        btn.classList.toggle("active", nextOn);
        btn.setAttribute("aria-pressed", nextOn ? "true" : "false");
        updateToolsBadge();
        showToast((group === "web" ? "Веб-поиск " : "Доступ к хосту ") + (nextOn ? "включён" : "выключен"));
      }).catch(function (err) {
        uiToast((isRU() ? "Ошибка переключения: " : "Toggle error: ") + err.message, "error");
      });
    });
  });

  var copyConvBtn = document.getElementById("akes-copy-conv-btn");
  if (copyConvBtn && msgList) {
    copyConvBtn.addEventListener("click", function () {
      var parts = [];
      msgList.querySelectorAll(".msg[data-role]").forEach(function (msgEl) {
        if (msgEl.classList.contains("msg-intermediate") || msgEl.dataset.intermediate === "1" || msgEl.classList.contains("msg-tool")) return;
        var role = msgEl.getAttribute("data-role") || "";
        var bodyEl = msgEl.querySelector(".msg-body");
        if (!bodyEl) return;
        var clone = bodyEl.cloneNode(true);
        clone.querySelectorAll(".thinking-block, .copy-btn, .agent-activity, .approval-card").forEach(function (n) { n.remove(); });
        clone.querySelectorAll("[data-plain-text]").forEach(function (comp) {
          var pt = comp.getAttribute("data-plain-text");
          if (pt && comp.parentNode) {
            var tn = document.createTextNode("\n" + pt + "\n");
            comp.parentNode.replaceChild(tn, comp);
          }
        });
        var txt = (clone.textContent || "").trim();
        if (!txt) return;
        var label = role === "user" ? "User" : ((msgEl.querySelector(".msg-role") && msgEl.querySelector(".msg-role").textContent.trim()) || "Assistant");
        parts.push("### " + label + "\n" + txt);
      });
      if (!parts.length) {
        showToast(isRU() ? "Диалог пуст" : "Conversation is empty");
        return;
      }
      copyText(parts.join("\n\n"), copyConvBtn);
    });
  }

  function removeMessagesFrom(card, inclusive) {
    if (!card || !msgList) return;
    var cur = inclusive ? card : card.nextElementSibling;
    while (cur) {
      var next = cur.nextElementSibling;
      if (cur.classList && cur.classList.contains("msg")) {
        cur.remove();
      }
      cur = next;
    }
  }

  function startLiveAssistantReply() {
    var aDiv = document.createElement("div");
    aDiv.className = "msg msg-assistant";
    aDiv.dataset.liveTurn = "1";
    aDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
    aDiv.querySelector(".msg-role").textContent = activeModelLabel();
    msgList.appendChild(aDiv);
    var aBody = aDiv.querySelector(".msg-body");
    msgList.scrollTop = msgList.scrollHeight;
    sendBtn.disabled = true;
    sendBtn.hidden = true;
    if (stopBtn) stopBtn.hidden = false;
    attachStream(aDiv, aBody, false, null, Date.now());
  }

  if (msgList && convId) {
    msgList.addEventListener("click", function (evt) {
      var copyBtn = evt.target.closest("[data-msg-copy]");
      if (copyBtn) {
        var msgEl = copyBtn.closest(".msg");
        var bodyEl = msgEl ? msgEl.querySelector(".msg-body") : null;
        if (bodyEl) {
          var clone = bodyEl.cloneNode(true);
          clone.querySelectorAll(".thinking-block, .copy-btn").forEach(function (n) { n.remove(); });
          copyText((clone.textContent || "").trim(), copyBtn);
        }
        return;
      }

      var delBtn = evt.target.closest("[data-msg-delete]");
      if (delBtn) {
        var delId = delBtn.getAttribute("data-msg-delete");
        uiModal({
          mode: "confirm",
          title: isRU() ? "Удалить сообщение" : "Delete message",
          message: isRU() ? "Удалить это сообщение и все последующие?" : "Delete this message and all subsequent messages?",
          danger: true,
          okText: isRU() ? "Удалить" : "Delete",
        }).then(function (ok) {
          if (!ok) return;
          fetch("/api/conversations/" + encodeURIComponent(convId) + "/messages/" + encodeURIComponent(delId) + "/delete", {
            method: "POST",
            headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() },
            credentials: "same-origin",
          }).then(function (r) {
            if (!r.ok) throw new Error("HTTP " + r.status);
            removeMessagesFrom(delBtn.closest(".msg"), true);
            uiToast(isRU() ? "Удалено" : "Deleted", "success");
          }).catch(function (err) { uiToast((isRU() ? "Ошибка удаления: " : "Delete error: ") + err.message, "error"); });
        });
        return;
      }

      var retryBtn = evt.target.closest("[data-msg-retry]");
      if (retryBtn) {
        var retryId = retryBtn.getAttribute("data-msg-retry");
        var retryCard = retryBtn.closest(".msg");
        retryBtn.disabled = true;
        fetch("/api/conversations/" + encodeURIComponent(convId) + "/messages/" + encodeURIComponent(retryId) + "/retry", {
          method: "POST",
          headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() },
          credentials: "same-origin",
        }).then(function (r) {
          if (!r.ok) throw new Error("HTTP " + r.status);
          var isAssistant = retryCard && retryCard.classList.contains("msg-assistant");
          if (!isAssistant && retryCard) {
            retryCard.removeAttribute("data-msg-id");
            retryCard.querySelectorAll(".msg-actions").forEach(function (el) { el.remove(); });
          } else if (isAssistant && retryCard) {
            var prevUser = retryCard.previousElementSibling;
            while (prevUser && !prevUser.classList.contains("msg-user")) prevUser = prevUser.previousElementSibling;
            if (prevUser) {
              prevUser.removeAttribute("data-msg-id");
              prevUser.querySelectorAll(".msg-actions").forEach(function (el) { el.remove(); });
            }
          }
          removeMessagesFrom(retryCard, isAssistant);
          startLiveAssistantReply();
        }).catch(function (err) {
          retryBtn.disabled = false;
          uiToast((isRU() ? "Ошибка повтора: " : "Retry error: ") + err.message, "error");
        });
        return;
      }

      var editBtn = evt.target.closest("[data-msg-edit]");
      if (editBtn) {
        var editId = editBtn.getAttribute("data-msg-edit");
        var card = editBtn.closest(".msg");
        var bEl = card ? card.querySelector(".msg-body") : null;
        if (!card || !bEl || card.querySelector(".msg-edit-box")) return;
        var origText = bEl.textContent || "";
        bEl.hidden = true;
        var box = document.createElement("div");
        box.className = "msg-edit-box";
        var ta = document.createElement("textarea");
        ta.className = "textarea";
        ta.value = origText;
        var row = document.createElement("div");
        row.className = "toolbar-row";
        var saveBtn = document.createElement("button");
        saveBtn.type = "button";
        saveBtn.className = "btn btn-primary btn-sm";
        saveBtn.textContent = "Сохранить и отправить";
        var cancelBtn = document.createElement("button");
        cancelBtn.type = "button";
        cancelBtn.className = "btn btn-sm";
        cancelBtn.textContent = "Отмена";
        row.appendChild(saveBtn);
        row.appendChild(cancelBtn);
        box.appendChild(ta);
        box.appendChild(row);
        card.appendChild(box);
        ta.focus();
        cancelBtn.addEventListener("click", function () {
          box.remove();
          bEl.hidden = false;
        });
        saveBtn.addEventListener("click", function () {
          var nextText = ta.value.trim();
          if (!nextText) return;
          saveBtn.disabled = true;
          var fd = new URLSearchParams();
          fd.set("content", nextText);
          fd.set("csrf_token", csrfToken());
          fetch("/api/conversations/" + encodeURIComponent(convId) + "/messages/" + encodeURIComponent(editId) + "/edit", {
            method: "POST",
            headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
            body: fd.toString(),
            credentials: "same-origin",
          }).then(function (r) {
            if (!r.ok) throw new Error("HTTP " + r.status);
            box.remove();
            bEl.textContent = nextText;
            bEl.hidden = false;
            card.removeAttribute("data-msg-id");
            card.querySelectorAll(".msg-actions").forEach(function (el) { el.remove(); });
            removeMessagesFrom(card, false);
            startLiveAssistantReply();
          }).catch(function (err) {
            saveBtn.disabled = false;
            uiToast((isRU() ? "Ошибка редактирования: " : "Edit error: ") + err.message, "error");
          });
        });
      }
    });
  }

  function updateToolsBadge() {
    var badge = document.getElementById("akes-tools-badge");
    if (!badge) return;
    var count = 0;
    document.querySelectorAll("#akes-tools-menu [data-tool-toggle].active").forEach(function () { count++; });
    var pipeSel = document.querySelector("#akes-tools-menu [data-pipeline-mode]");
    if (pipeSel && pipeSel.value && pipeSel.value !== "inherit") count++;
    badge.textContent = String(count);
    badge.hidden = count === 0;
    var toolsBtn = document.getElementById("akes-tools-btn");
    if (toolsBtn) toolsBtn.classList.toggle("active", count > 0);
  }
  updateToolsBadge();

  function closeAllPopovers(except) {
    document.querySelectorAll(".composer-popover").forEach(function (pop) {
      if (pop === except) return;
      pop.hidden = true;
      var wrap = pop.closest(".popover-wrap");
      var trig = wrap ? wrap.querySelector("[aria-expanded]") : null;
      if (trig) trig.setAttribute("aria-expanded", "false");
    });
  }

  (function initToolsPopover() {
    var btn = document.getElementById("akes-tools-btn");
    var menu = document.getElementById("akes-tools-menu");
    if (!btn || !menu) return;
    btn.addEventListener("click", function (evt) {
      evt.stopPropagation();
      var willOpen = menu.hidden;
      closeAllPopovers(willOpen ? menu : null);
      menu.hidden = !willOpen;
      btn.setAttribute("aria-expanded", willOpen ? "true" : "false");
    });
    var pipeSel = menu.querySelector("[data-pipeline-mode]");
    if (pipeSel) {
      pipeSel.addEventListener("change", function () { setTimeout(updateToolsBadge, 0); });
    }
  })();

  document.addEventListener("click", function (evt) {
    if (!evt.target.closest(".popover-wrap")) {
      closeAllPopovers(null);
    }
  });
  document.addEventListener("keydown", function (evt) {
    if (evt.key === "Escape") closeAllPopovers(null);
  });

  function shortModelLabel(id) {
    if (!id) return "Модель";
    var parts = id.split("/");
    return parts.length > 1 ? parts[parts.length - 1] : id;
  }

  function syncGeminiPickerUI(btn) {
    if (!btn) return;
    var ids = (btn.getAttribute("data-gemini-picker") || "").split("|");
    var connSel = document.getElementById(ids[0]);
    var modelSel = document.getElementById(ids[1]);
    if (!connSel || !modelSel) return;
    var nameEl = btn.querySelector(".gemini-model-name");
    var curModel = modelSel.value || "";
    if (nameEl) nameEl.textContent = shortModelLabel(curModel);
    btn.title = curModel || "Выбрать модель";

    var wrap = btn.closest(".popover-wrap");
    if (!wrap) return;
    var popConn = wrap.querySelector(".model-popover-conn");
    var listEl = wrap.querySelector(".model-list");
    var searchEl = wrap.querySelector(".model-search");
    if (popConn) {
      popConn.innerHTML = connSel.innerHTML;
      popConn.value = connSel.value;
    }
    if (listEl) {
      var q = searchEl ? (searchEl.value || "").trim().toLowerCase() : "";
      listEl.innerHTML = "";
      Array.from(modelSel.options).forEach(function (opt) {
        if (!opt.value) return;
        if (q && opt.value.toLowerCase().indexOf(q) === -1 && opt.textContent.toLowerCase().indexOf(q) === -1) return;
        var item = document.createElement("button");
        item.type = "button";
        item.className = "model-opt" + (opt.value === curModel ? " active" : "");
        item.setAttribute("role", "option");
        item.setAttribute("aria-selected", opt.value === curModel ? "true" : "false");
        item.title = opt.value;
        var lbl = document.createElement("span");
        lbl.className = "model-opt-label";
        lbl.textContent = opt.textContent;
        item.appendChild(lbl);
        if (opt.value === curModel) {
          var chk = document.createElement("span");
          chk.textContent = "✓";
          item.appendChild(chk);
        }
        item.addEventListener("click", function () {
          modelSel.value = opt.value;
          modelSel.dispatchEvent(new Event("change", { bubbles: true }));
          syncGeminiPickerUI(btn);
          closeAllPopovers(null);
        });
        listEl.appendChild(item);
      });
    }
  }

  document.querySelectorAll("[data-gemini-picker]").forEach(function (btn) {
    var wrap = btn.closest(".popover-wrap");
    var pop = wrap ? wrap.querySelector(".model-popover") : null;
    var popConn = wrap ? wrap.querySelector(".model-popover-conn") : null;
    var searchEl = wrap ? wrap.querySelector(".model-search") : null;
    var ids = (btn.getAttribute("data-gemini-picker") || "").split("|");
    var connSel = document.getElementById(ids[0]);
    var modelSel = document.getElementById(ids[1]);

    syncGeminiPickerUI(btn);

    btn.addEventListener("click", function (evt) {
      evt.stopPropagation();
      if (!pop) return;
      var willOpen = pop.hidden;
      closeAllPopovers(willOpen ? pop : null);
      pop.hidden = !willOpen;
      btn.setAttribute("aria-expanded", willOpen ? "true" : "false");
      if (willOpen) {
        syncGeminiPickerUI(btn);
        if (searchEl && modelSel && modelSel.options.length > 6) {
          searchEl.hidden = false;
          searchEl.value = "";
          setTimeout(function () { searchEl.focus(); }, 20);
        } else if (searchEl) {
          searchEl.hidden = true;
        }
      }
    });
    if (popConn && connSel) {
      popConn.addEventListener("change", function () {
        connSel.value = popConn.value;
        connSel.dispatchEvent(new Event("change", { bubbles: true }));
      });
    }
    if (searchEl) {
      searchEl.addEventListener("input", function () { syncGeminiPickerUI(btn); });
      searchEl.addEventListener("click", function (evt) { evt.stopPropagation(); });
    }
    if (modelSel) {
      modelSel.addEventListener("change", function () { syncGeminiPickerUI(btn); });
    }
  });

  function bindProviderModelPicker(connSelId, modelSelId, autoSwitch) {
    var connSel = document.getElementById(connSelId);
    var modelSel = document.getElementById(modelSelId);
    if (!connSel || !modelSel) return;
    var statusEl = document.getElementById("akes-model-status");
    var geminiBtn = document.querySelector('[data-gemini-picker="' + connSelId + '|' + modelSelId + '"]');

    function persistModelChoice() {
      if (!autoSwitch) return;
      var targetConvId = connSel.getAttribute("data-conv-id") || convId;
      if (!targetConvId) return;
      var body = new URLSearchParams();
      body.set("connection_id", connSel.value || "");
      body.set("model_id", modelSel.value || "");
      body.set("csrf_token", csrfToken());
      if (statusEl) {
        statusEl.textContent = "...";
        statusEl.hidden = false;
      }
      fetch("/conversations/" + encodeURIComponent(targetConvId) + "/model", {
        method: "POST",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
        body: body.toString(),
        credentials: "same-origin",
      }).then(function (r) {
        if (!r.ok) throw new Error("HTTP " + r.status);
        connSel.setAttribute("data-active-model", modelSel.value || "");
        if (statusEl) {
          statusEl.textContent = "✓";
          setTimeout(function () { statusEl.hidden = true; }, 1200);
        }
      }).catch(function () {
        if (statusEl) statusEl.textContent = "!";
      });
    }

    function populateModels(connId, preferModel, thenSave, cached) {
      if (!connId) return;
      var params = new URLSearchParams({ chat: "1" });
      if (cached) params.set("cached", "1");
      if (preferModel) params.set("selected", preferModel);
      fetch("/api/providers/" + encodeURIComponent(connId) + "/models?" + params, { credentials: "same-origin" })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          var models = (data && data.models) ? data.models : [];
          if (connSel.value !== connId) return;
          if (cached && models.length <= 1) {
            populateModels(connId, preferModel, thenSave, false);
            return;
          }
          if (!models.length) {
            if (thenSave) {
              modelSel.replaceChildren();
              if (statusEl) {
                statusEl.textContent = document.documentElement.lang === "ru" ? "Нет моделей чата" : "No chat models";
                statusEl.hidden = false;
              }
            }
            return;
          }
          var target = preferModel || data.current || models[0];
          modelSel.innerHTML = "";
          models.forEach(function (m) {
            var opt = document.createElement("option");
            opt.value = m;
            opt.textContent = m;
            if (m === target) opt.selected = true;
            modelSel.appendChild(opt);
          });
          syncGeminiPickerUI(geminiBtn);
          if (thenSave) persistModelChoice();
        })
        .catch(function () {
          if (thenSave && statusEl) {
            statusEl.textContent = "!";
            statusEl.hidden = false;
          }
        });
    }

    if (connSel.value && modelSel.options.length <= 1) {
      populateModels(connSel.value, connSel.getAttribute("data-active-model") || "", false, true);
    }
    connSel.addEventListener("change", function () {
      var opt = connSel.options[connSel.selectedIndex];
      var defModel = opt ? (opt.getAttribute("data-default-model") || "") : "";
      populateModels(connSel.value, defModel, autoSwitch);
    });
    if (autoSwitch) {
      modelSel.addEventListener("change", persistModelChoice);
    }
  }

  bindProviderModelPicker("akes-chat-conn", "akes-chat-model", true);
  bindProviderModelPicker("akes-welcome-conn", "akes-welcome-model", false);

  if (msgInput) {
    msgInput.addEventListener("input", function () {
      msgInput.style.height = "auto";
      msgInput.style.height = Math.min(msgInput.scrollHeight, 200) + "px";
    });
    msgInput.addEventListener("keydown", function (evt) {
      if (evt.key === "Enter" && !evt.shiftKey && !evt.isComposing) {
        evt.preventDefault();
        if (chatForm.requestSubmit) {
          chatForm.requestSubmit();
        } else {
          chatForm.dispatchEvent(new Event("submit", { cancelable: true }));
        }
      }
    });
  }

  chatForm.addEventListener("submit", function (evt) {
    if (!convId) {
      evt.preventDefault();
      var firstText = msgInput ? msgInput.value.trim() : "";
      if (!firstText) return;
      if (sendBtn) sendBtn.disabled = true;
      var projSel = document.getElementById("akes-welcome-project");
      var connSel = document.getElementById("akes-welcome-conn");
      var modelSel = document.getElementById("akes-welcome-model");
      var initBody = new URLSearchParams();
      initBody.set("content", firstText);
      if (projSel && projSel.value) initBody.set("project_id", projSel.value);
      if (connSel && connSel.value) initBody.set("connection_id", connSel.value);
      if (modelSel && modelSel.value) initBody.set("model_id", modelSel.value);
      if (attHidden && attHidden.value) initBody.set("attachment_ids", attHidden.value);
      initBody.set("async", "1");
      initBody.set("csrf_token", csrfToken());
      fetch("/api/chat", {
        method: "POST",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
        body: initBody.toString(),
        credentials: "same-origin",
      }).then(function (r) {
        if (!r.ok) return r.text().then(function (t) { throw new Error(t || ("HTTP " + r.status)); });
        return r.json();
      }).then(function (data) {
        if (data && data.conversation_id) {
          window.location.href = "/?conv=" + encodeURIComponent(data.conversation_id);
        } else {
          window.location.reload();
        }
      }).catch(function (err) {
        if (sendBtn) sendBtn.disabled = false;
        uiToast((isRU() ? "Ошибка отправки: " : "Send error: ") + (err ? err.message : "unknown"), "error");
      });
      return;
    }
    if (!window.EventSource) return; // fallback to normal form POST
    evt.preventDefault();
    var text = msgInput.value.trim();
    var attIds = attHidden.value;
    if (!text && !attIds) return;

    if (stopBtn && !stopBtn.hidden && text && !attIds) {
      var steerBody = new URLSearchParams();
      steerBody.set("content", text);
      steerBody.set("csrf_token", csrfToken());
      msgInput.value = "";
      fetch("/api/conversations/" + convId + "/steer", {
        method: "POST",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
        body: steerBody.toString(),
        credentials: "same-origin",
      }).then(function (r) { return r.json(); }).then(function (d) {
        if (d && d.steered) {
          var sDiv = document.createElement("div");
          sDiv.className = "msg msg-user";
          var sBody = document.createElement("div");
          sBody.className = "msg-body";
          sBody.textContent = text;
          sDiv.appendChild(sBody);
          msgList.appendChild(sDiv);
          msgList.scrollTop = msgList.scrollHeight;
          uiToast(isRU() ? "Корректировка передана агенту" : "Steering sent to agent", "info");
        }
      }).catch(function () {});
      return;
    }

    // Append user bubble immediately (no "user" header)
    var uDiv = document.createElement("div");
    uDiv.className = "msg msg-user";
    if (pendingAttachments.length > 0) {
      var attsDiv = document.createElement("div");
      attsDiv.className = "msg-atts";
      pendingAttachments.forEach(function (att) {
        var lnk = document.createElement("a");
        lnk.href = "/attachments/" + encodeURIComponent(att.id);
        lnk.target = "_blank";
        lnk.className = "msg-att-link";
        if (att.kind === "image") {
          var im = document.createElement("img");
          im.src = "/attachments/" + encodeURIComponent(att.id);
          im.alt = att.safe_name || "image";
          im.className = "msg-att-img";
          lnk.appendChild(im);
        } else {
          var bd = document.createElement("span");
          bd.className = "badge";
          bd.textContent = "📎 " + (att.safe_name || "file");
          lnk.appendChild(bd);
        }
        attsDiv.appendChild(lnk);
      });
      uDiv.appendChild(attsDiv);
    }
    var uBody = document.createElement("div");
    uBody.className = "msg-body";
    uBody.textContent = text;
    uDiv.appendChild(uBody);
    msgList.appendChild(uDiv);

    var aDiv = document.createElement("div");
    aDiv.className = "msg msg-assistant";
    aDiv.dataset.liveTurn = "1";
    aDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
    aDiv.querySelector(".msg-role").textContent = activeModelLabel();
    msgList.appendChild(aDiv);
    var aBody = aDiv.querySelector(".msg-body");
    var pendingTyping = createTypingIndicator("Отправка...");
    aDiv.insertBefore(pendingTyping, aBody);
    msgList.scrollTop = msgList.scrollHeight;

    sendBtn.disabled = true;
    sendBtn.hidden = true;
    if (stopBtn) stopBtn.hidden = false;

    var body = new URLSearchParams();
    body.set("content", text);
    body.set("attachment_ids", attIds);
    body.set("async", "1");
    body.set("csrf_token", csrfToken());
    if (new URLSearchParams(window.location.search).get("diagnostics") === "1") body.set("diagnostics", "1");
    var reqStartedAt = Date.now();
    if (activePostAbort) activePostAbort.abort();
    activePostAbort = new AbortController();
    fetch("/api/conversations/" + convId + "/messages", {
      method: "POST",
      headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
      body: body.toString(),
      credentials: "same-origin",
      signal: activePostAbort.signal,
    }).then(function (r) {
      activePostAbort = null;
      if (!r.ok) return r.text().then(function (t) { throw new Error(t || ("HTTP " + r.status)); });
      if (pendingTyping && pendingTyping.parentNode) pendingTyping.parentNode.removeChild(pendingTyping);
      attachStream(aDiv, aBody, false, uDiv, reqStartedAt);
    }).catch(function (err) {
      activePostAbort = null;
      if (pendingTyping && pendingTyping.parentNode) pendingTyping.parentNode.removeChild(pendingTyping);
      if (streamSource) streamSource.close();
      if (err && err.name === "AbortError") {
        delete aDiv.dataset.liveTurn;
        aBody.textContent = "Остановлено пользователем.";
      } else {
        delete aDiv.dataset.liveTurn;
        aBody.textContent = "Ошибка: " + err.message;
      }
      sendBtn.disabled = false;
      sendBtn.hidden = false;
      if (stopBtn) stopBtn.hidden = true;
    });

    msgInput.value = "";
    msgInput.style.height = "auto";
    pendingAttachments = [];
    syncAttachmentUI();
  });

  // Cross-device / multi-tab real-time sync (sidebar conversations + active chat messages).
  var syncBusy = false;
  function syncCrossDevice() {
    if (syncBusy || document.visibilityState === "hidden") return;
    if ((streamSource && streamSource.readyState !== 2) || activePostAbort) return;
    syncBusy = true;
    var url = "/api/sync" + (convId ? ("?conv=" + encodeURIComponent(convId)) : "");
    fetch(url, { headers: { "Accept": "application/json" }, credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (data) {
        if (!data) return;
        var sidebar = document.querySelector(".sidebar-history");
        if (sidebar && Array.isArray(data.conversations)) {
          for (var i = data.conversations.length - 1; i >= 0; i--) {
            var c = data.conversations[i];
            if (!c || !c.id) continue;
            var existingRow = sidebar.querySelector('[data-conv-row="' + CSS.escape(c.id) + '"]');
            if (!existingRow) {
              var row = document.createElement("div");
              row.className = "history-row" + (c.id === convId ? " active" : "") + (c.pinned ? " pinned" : "");
              row.setAttribute("data-conv-row", c.id);
              var lnk = document.createElement("a");
              lnk.className = "history-item";
              lnk.href = "/?conv=" + encodeURIComponent(c.id);
              lnk.title = c.title || "";
              lnk.textContent = (c.pinned ? "📌 " : "") + (c.title || "Новый диалог");
              row.appendChild(lnk);
              var firstNonPinned = sidebar.querySelector(".history-row:not(.pinned)");
              if (c.pinned || !firstNonPinned) {
                sidebar.insertBefore(row, sidebar.firstChild);
              } else {
                sidebar.insertBefore(row, firstNonPinned);
              }
            } else {
              var linkEl = existingRow.querySelector(".history-item");
              var expected = (c.pinned ? "📌 " : "") + (c.title || "");
              if (linkEl && c.title && linkEl.textContent.trim() !== expected.trim()) {
                linkEl.textContent = expected;
                linkEl.title = c.title;
              }
            }
          }
        }
        if (msgList && convId && Array.isArray(data.messages)) {
          var nearBottom = (msgList.scrollHeight - msgList.scrollTop - msgList.clientHeight) < 120;
          var appended = false;
          data.messages.forEach(function (m) {
            if (!m || !m.id || (m.role !== "user" && m.role !== "assistant")) return;
            if (!m.content || !m.content.trim()) return;

            // 1. Skip intermediate tool-step assistant messages
            if (m.role === "assistant" && m.tool_calls && m.tool_calls.length > 0) return;

            // 2. Skip assistant messages with only thinking tags and no actual user response
            if (m.role === "assistant" && !m.content.replace(/<think>[\s\S]*?<\/think>/gi, "").trim()) return;

            // 3. Prevent duplicate user bubble: bind ID to existing user bubble
            if (m.role === "user") {
              if (msgList.querySelector('.msg-user[data-msg-id="' + CSS.escape(m.id) + '"]')) return;
              var unassigned = msgList.querySelector('.msg-user:not([data-msg-id])');
              if (unassigned) {
                unassigned.setAttribute("data-msg-id", m.id);
                appendMsgActions(unassigned, "user", m.id);
                return;
              }
              // Fallback for retried/edited user message whose old ID was deleted on the server:
              var userBubbles = msgList.querySelectorAll('.msg-user');
              for (var ui = userBubbles.length - 1; ui >= 0; ui--) {
                var ub = userBubbles[ui];
                var ubBody = ub.querySelector(".msg-body");
                var ubText = ubBody ? ubBody.textContent.trim() : "";
                if (ubText === m.content.trim()) {
                  ub.setAttribute("data-msg-id", m.id);
                  appendMsgActions(ub, "user", m.id);
                  return;
                }
              }
            }

            // 4. If message already exists in DOM, skip
            if (msgList.querySelector('[data-msg-id="' + CSS.escape(m.id) + '"]')) return;

            // 5. If this is an assistant message and there is an active live turn, don't create a second bubble
            if (m.role === "assistant") {
              if (msgList.querySelector('[data-live-turn="1"]')) return;
              var unassignedA = msgList.querySelector('.msg-assistant:not([data-msg-id]):not([data-live-turn="1"])');
              if (unassignedA) {
                unassignedA.setAttribute("data-msg-id", m.id);
                appendMsgActions(unassignedA, "assistant", m.id, m.duration_ms || 0);
                return;
              }
            }

            var div = document.createElement("div");
            div.className = "msg " + (m.role === "user" ? "msg-user" : "msg-assistant");
            if (m.role === "assistant") {
              var roleEl = document.createElement("div");
              roleEl.className = "msg-role";
              roleEl.textContent = m.model_id || activeModelLabel();
              div.appendChild(roleEl);
            }
            var bodyEl = document.createElement("div");
            bodyEl.className = "msg-body";
            if (m.role === "assistant") {
              bodyEl.innerHTML = renderSafeMarkdown(m.content);
            } else {
              bodyEl.textContent = m.content;
            }
            div.appendChild(bodyEl);
            appendMsgActions(div, m.role, m.id, m.duration_ms || 0);
            msgList.appendChild(div);
            appended = true;
          });
          if (appended && nearBottom) {
            msgList.scrollTop = msgList.scrollHeight;
          }
          if (data.running && (Date.now() - lastTurnFinishedAt > 3500) && (!streamSource || streamSource.readyState === 2) && !msgList.querySelector('[data-live-turn="1"]')) {
            var liveDiv = document.createElement("div");
            liveDiv.className = "msg msg-assistant";
            liveDiv.dataset.liveTurn = "1";
            liveDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
            liveDiv.querySelector(".msg-role").textContent = activeModelLabel();
            msgList.appendChild(liveDiv);
            sendBtn.disabled = true;
            sendBtn.hidden = true;
            if (stopBtn) stopBtn.hidden = false;
            attachStream(liveDiv, liveDiv.querySelector(".msg-body"), false);
          }
        }
      })
      .catch(function () {})
      .finally(function () { syncBusy = false; });
  }
  setInterval(syncCrossDevice, 3000);
  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "visible") syncCrossDevice();
  });

  var localModelList = document.querySelector("[data-local-model-list]");
  if (localModelList) {
    var localStatus = document.querySelector("[data-local-model-status]");
    var csrfMeta = document.querySelector('meta[name="csrf-token"]');
    var csrfToken = csrfMeta ? csrfMeta.content : "";
    var localImport = document.querySelector("[data-local-model-import]");
    function localPost(url, body, isForm) {
      return fetch(url, { method: "POST", credentials: "same-origin", headers: Object.assign({ "X-CSRF-Token": csrfToken }, isForm ? {} : { "Content-Type": "application/json" }), body: body });
    }
    function refreshLocalModels() {
      fetch("/api/local-models", { credentials: "same-origin" }).then(function (r) { if (!r.ok) throw new Error("Request failed"); return r.json(); }).then(function (data) {
        var resourceForm=document.querySelector("[data-local-decision-settings]");if(resourceForm){resourceForm.elements.cpu_threads.value=data.cpu_threads||2;resourceForm.elements.timeout_ms.value=data.timeout_ms||750;}
        localModelList.replaceChildren();
        (data.models || []).forEach(function (model) {
          var row = document.createElement("div"); row.className = "toolbar-row"; row.style.cssText = "justify-content:space-between;border-top:1px solid var(--border);padding:.55rem 0;gap:.5rem;flex-wrap:wrap";
          var label = document.createElement("span"); label.textContent = model.name + " · " + model.version + " · " + model.compatibility_status + (model.active ? " · active" : ""); row.appendChild(label);
          var actions = document.createElement("span"); actions.className = "toolbar-row";
          if (!model.active && model.compatibility_status === "compatible") { var activate=document.createElement("button");activate.type="button";activate.className="btn btn-sm";activate.textContent="Activate";activate.onclick=function(){localPost("/api/local-models/activate",JSON.stringify({id:model.id,version:model.version})).then(refreshLocalModels).catch(function(){localStatus.textContent="Activation failed";});};actions.appendChild(activate); }
          if (!model.active) { var del=document.createElement("button");del.type="button";del.className="btn btn-sm";del.textContent="Delete";del.onclick=function(){localPost("/api/local-models/delete",JSON.stringify({id:model.id,version:model.version})).then(refreshLocalModels).catch(function(){localStatus.textContent="Delete failed";});};actions.appendChild(del); }
          row.appendChild(actions);localModelList.appendChild(row);
        });
        if (!data.models || !data.models.length) localModelList.textContent="No local models installed.";
        var runtimeList=document.querySelector("[data-local-runtime-list]");runtimeList.replaceChildren();(data.runtimes||[]).forEach(function(runtime){var row=document.createElement("div");row.className="toolbar-row";row.style.cssText="justify-content:space-between;gap:.4rem";var label=document.createElement("span");label.textContent="ONNX Runtime "+runtime.version+" · "+runtime.platform+" · "+runtime.size_bytes+" bytes";row.appendChild(label);var remove=document.createElement("button");remove.type="button";remove.className="btn btn-sm";remove.textContent="Remove";remove.onclick=function(){localPost("/api/local-models/runtimes/delete",JSON.stringify({version:runtime.version,platform:runtime.platform})).then(function(r){if(!r.ok)throw new Error();refreshLocalModels();}).catch(function(){localStatus.textContent="Runtime is still in use or could not be removed.";});};row.appendChild(remove);runtimeList.appendChild(row);});
        var runtimes=(data.runtimes||[]).map(function(runtime){return runtime.version+" "+runtime.platform;}).join(", ");localStatus.textContent="Decision Service: " + (data.decision_enabled ? "ready" : "disabled") + (runtimes ? " · ONNX Runtime: "+runtimes : "");
      }).catch(function(){localStatus.textContent="Local model manager is unavailable.";});
    }
    document.querySelector("[data-local-model-refresh]").addEventListener("click",refreshLocalModels);
    document.querySelector("[data-local-model-updates]").addEventListener("click",function(){localStatus.textContent="Checking the built-in model catalog…";fetch("/api/local-models/updates",{credentials:"same-origin"}).then(function(r){if(!r.ok)throw new Error();return r.json();}).then(function(data){var updates=data.updates||[];localStatus.textContent=updates.length?updates.map(function(model){return "Update available: "+model.name+" "+model.version;}).join(" · "):"All catalog models are up to date.";}).catch(function(){localStatus.textContent="Could not check model updates.";});});
    document.querySelector("[data-local-model-import-toggle]").addEventListener("click",function(){localImport.hidden=!localImport.hidden;});
    document.querySelector("[data-local-model-disable]").addEventListener("click",function(){localPost("/api/local-models/deactivate","{}").then(function(r){if(!r.ok)throw new Error();refreshLocalModels();}).catch(function(){localStatus.textContent="Could not deactivate while requests are running.";});});
    var cancelDownload=document.querySelector("[data-local-model-cancel]"),pendingModel=null,progressTimer=null;
    cancelDownload.addEventListener("click",function(){if(!pendingModel)return;localPost("/api/local-models/cancel",JSON.stringify(pendingModel)).then(function(){localStatus.textContent="Cancelling model download…";}).catch(function(){localStatus.textContent="Could not cancel download.";});});
    document.querySelector("[data-local-model-catalog]").addEventListener("click",function(){
      localStatus.textContent="Downloading Julia INT8 artifacts…";
      fetch("/api/local-models/catalog",{credentials:"same-origin"}).then(function(r){if(!r.ok)throw new Error();return r.json();}).then(function(specs){if(!specs.length)throw new Error();var spec=specs[0];pendingModel={id:spec.ID,version:spec.Version};cancelDownload.hidden=false;if(progressTimer)clearInterval(progressTimer);progressTimer=setInterval(function(){fetch("/api/local-models/progress?id="+encodeURIComponent(pendingModel.id)+"&version="+encodeURIComponent(pendingModel.version),{credentials:"same-origin"}).then(function(r){return r.json();}).then(function(p){if(p.status)localStatus.textContent="Download: "+p.status+" · "+p.artifact+" · "+p.bytes+" / "+p.total+" bytes";if(p.status==="complete"||p.status==="failed"||p.status==="cancelled"){clearInterval(progressTimer);cancelDownload.hidden=true;pendingModel=null;}});},700);return localPost("/api/local-models/install",JSON.stringify(spec)).then(function(r){if(!r.ok)throw new Error("Install failed");return r.json();});}).then(function(){localStatus.textContent="Julia model and verified runtime installed.";refreshLocalModels();}).catch(function(){localStatus.textContent="Download or compatibility validation failed.";}).finally(function(){if(progressTimer)clearInterval(progressTimer);cancelDownload.hidden=true;pendingModel=null;});
    });
    localImport.addEventListener("submit",function(ev){
      ev.preventDefault();var files=localImport.querySelector('[name="files"]').files;if(!files.length)return;
      var form=new FormData();var artifacts=[];Array.prototype.forEach.call(files,function(file){artifacts.push({Name:file.name,URL:"",SHA256:"",Size:file.size});form.append("files",file,file.name);});
      var spec={ID:localImport.querySelector('[name="model_id"]').value,Name:"Imported decision model",Version:localImport.querySelector('[name="version"]').value,Revision:"local",Source:"local",Purpose:"decision",Runtime:"onnxruntime",Adapter:"julia15",Format:"onnx",License:"",ContextWindow:1024,Capabilities:["choice","score","noul"],Artifacts:artifacts};form.append("spec",JSON.stringify(spec));localStatus.textContent="Validating model and obtaining the pinned runtime if needed…";
      localPost("/api/local-models/import",form,true).then(function(r){return r.text().then(function(t){if(!r.ok)throw new Error(t);return t;});}).then(function(){localStatus.textContent="Model imported and compatibility checked.";localImport.reset();refreshLocalModels();}).catch(function(e){localStatus.textContent=e.message||"Import failed.";});
    });
    document.querySelector("[data-local-decision-settings]").addEventListener("submit",function(ev){ev.preventDefault();var form=ev.currentTarget;localPost("/api/local-models/settings",JSON.stringify({cpu_threads:Number(form.elements.cpu_threads.value),timeout_ms:Number(form.elements.timeout_ms.value)})).then(function(r){if(!r.ok)throw new Error("Deactivate the service before changing runtime settings.");localStatus.textContent="Decision Service resource settings saved.";}).catch(function(error){localStatus.textContent=error.message;});});
    refreshLocalModels();
  }

  document.querySelectorAll("[data-task-evidence]").forEach(function (form) {
    form.addEventListener("submit", function (event) {
      event.preventDefault(); var csrf=document.querySelector('meta[name="csrf-token"]');
      fetch("/tasks/"+encodeURIComponent(form.dataset.taskId)+"/evidence",{method:"POST",credentials:"same-origin",headers:{"Content-Type":"application/json","X-CSRF-Token":csrf?csrf.content:""},body:JSON.stringify({criterion_id:form.dataset.criterionId,artifact:form.elements.artifact.value,status:form.elements.status.value})})
        .then(function(response){if(!response.ok)return response.text().then(function(message){throw new Error(message);});location.reload();})
        .catch(function(error){var note=document.createElement("span");note.className="muted";note.textContent=error.message||"Evidence could not be recorded";form.appendChild(note);});
    });
  });
})();
