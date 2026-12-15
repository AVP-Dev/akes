(function () {
  "use strict";

  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") : "";
  }

  function isRU() {
    return document.documentElement.lang === "ru";
  }

  // Current conversation id shared by sync, unread tracking, and history modal.
  // initChatSection owns the chat form; this mirror stays in sync with it.
  var currentConvId = "";
  function refreshCurrentConvId() {
    var f = document.getElementById("akes-chat-form");
    currentConvId = (f && f.getAttribute("data-conv-id")) || "";
    return currentConvId;
  }
  refreshCurrentConvId();

  function emptyAssistantCompletionText(isRussian) {
    return isRussian
      ? "Модель завершила ответ без текста. Запрос сохранён — попробуйте повторить его."
      : "The model finished without a visible answer. Your request is saved; please retry.";
  }

  function terminalAssistantContent(event) {
    return event && typeof event.content === "string" ? event.content : "";
  }

  function uiToast(message, kind, durationMs) {
    var stack = document.getElementById("akes-toast-stack");
    if (!stack || !message) return;
    while (stack.children.length >= 4) {
      stack.firstElementChild.remove();
    }
    var el = document.createElement("div");
    el.className = "akes-toast" + (kind ? " " + kind : "");
    var span = document.createElement("span");
    span.textContent = message;
    var closeBtn = document.createElement("button");
    closeBtn.type = "button";
    closeBtn.className = "akes-toast-close";
    closeBtn.setAttribute("aria-label", "Close");
    closeBtn.textContent = "×";
    function dismiss() {
      if (!el.parentNode || el.classList.contains("is-leaving")) return;
      el.classList.add("is-leaving");
      setTimeout(function () { if (el.parentNode) el.remove(); }, 160);
    }
    closeBtn.addEventListener("click", dismiss);
    el.appendChild(span);
    el.appendChild(closeBtn);
    stack.appendChild(el);
    var timeoutMs = Number(durationMs) > 0 ? Number(durationMs) : 4200;
    var timer = setTimeout(dismiss, timeoutMs);
    el.addEventListener("mouseenter", function () { clearTimeout(timer); });
    el.addEventListener("mouseleave", function () { timer = setTimeout(dismiss, 1800); });
    el.addEventListener("focusin", function () { clearTimeout(timer); });
    el.addEventListener("focusout", function () { timer = setTimeout(dismiss, 1800); });
  }

  function isDesktopNotifyMuted() {
    try { return window.localStorage && localStorage.getItem("akes_desktop_notify") === "off"; } catch (_) { return false; }
  }
  function setDesktopNotifyMuted(muted) {
    try {
      if (!window.localStorage) return;
      if (muted) localStorage.setItem("akes_desktop_notify", "off");
      else localStorage.setItem("akes_desktop_notify", "on");
    } catch (_) {}
  }
  function getTauriNotifyInvoke() {
    if (typeof window === "undefined") return null;
    if (window.__TAURI__ && window.__TAURI__.core && typeof window.__TAURI__.core.invoke === "function") {
      return window.__TAURI__.core.invoke;
    }
    if (window.__TAURI_INTERNALS__ && typeof window.__TAURI_INTERNALS__.invoke === "function") {
      return window.__TAURI_INTERNALS__.invoke;
    }
    return null;
  }

  function getDesktopExternalNavigate() {
    if (window.__TAURI__ && window.__TAURI__.core) {
      return function (url) { window.location.href = url; };
    }
    if (window.__TAURI_INTERNALS__ && typeof window.__TAURI_INTERNALS__.invoke === "function") {
      return function (url) { window.location.href = url; };
    }
    return null;
  }

  function handleDesktopExternalLinkClick(evt, navigate) {
    if (!navigate || evt.defaultPrevented || evt.button !== 0) return;
    var link = evt.target && evt.target.closest ? evt.target.closest("a[href]") : null;
    if (!link) return;
    var url;
    try { url = new URL(link.href, window.location.href); } catch (_) { return; }
    if ((url.protocol !== "http:" && url.protocol !== "https:") || url.origin === window.location.origin) return;
    evt.preventDefault();
    evt.stopImmediatePropagation();
    navigate(url.href);
  }

  document.addEventListener("click", function (evt) {
    handleDesktopExternalLinkClick(evt, getDesktopExternalNavigate());
  }, true);
  function isDesktopNotifyUnfocused(force) {
    if (force) return true;
    var unfocused = document.hidden || (typeof document.hasFocus === "function" && !document.hasFocus());
    return Boolean(unfocused);
  }
  function canFireDesktopNotify(force) {
    if (isDesktopNotifyMuted() || !isDesktopNotifyUnfocused(force)) return false;
    if (getTauriNotifyInvoke()) return true;
    if (typeof window === "undefined" || !("Notification" in window)) return false;
    return Notification.permission === "granted";
  }
  function stripMarkdownSnippet(text, maxLen) {
    var s = String(text || "")
      .replace(/```[\s\S]*?```/g, " [code] ")
      .replace(/`([^`]+)`/g, "$1")
      .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
      .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
      .replace(/[#>*_~|-]+/g, " ")
      .replace(/\s+/g, " ")
      .trim();
    var limit = maxLen || 140;
    return s.length > limit ? (s.slice(0, limit - 1) + "…") : s;
  }
  function sendDesktopNotification(title, body, tag, force) {
    if (!canFireDesktopNotify(force)) return;
    var cleanTitle = title || "AKES";
    var cleanBody = stripMarkdownSnippet(body, 140);
    var tauriInvoke = getTauriNotifyInvoke();
    if (tauriInvoke) {
      tauriInvoke("plugin:notification|notify", {
        options: {
          title: cleanTitle,
          body: cleanBody,
        },
      }).catch(function () {
        if (force) {
          var ru = isRU();
          uiToast(ru
            ? "Обновите приложение AKES Desktop (Servers → Check Desktop Update…), чтобы включить системные уведомления."
            : "Update AKES Desktop (Servers → Check Desktop Update…) to enable native OS notifications.", "warning");
        }
      });
      return;
    }
    try {
      var n = new Notification(cleanTitle, {
        body: cleanBody,
        tag: tag || "akes-event",
        icon: "/static/icon-192.png",
      });
      n.onclick = function () {
        try { window.focus(); } catch (_) {}
        try { n.close(); } catch (_) {}
      };
      setTimeout(function () { try { n.close(); } catch (_) {} }, 7000);
    } catch (_) {}
  }
  function initDesktopNotificationsUI() {
    var btn = document.querySelector("[data-desktop-notify-btn]");
    var statusEl = document.querySelector("[data-desktop-notify-status]");
    var testBtn = document.querySelector("[data-desktop-notify-test]");
    if (!btn || !statusEl) return;
    var ru = isRU();
    var tauriReady = false;
    var tauriBlockedLegacy = false;

    function syncState() {
      var tauriInvoke = getTauriNotifyInvoke();
      if (tauriInvoke) {
        statusEl.textContent = ru ? "Проверка…" : "Checking…";
        statusEl.className = "meta-chip";
        tauriInvoke("plugin:notification|is_permission_granted").then(function (granted) {
          tauriBlockedLegacy = false;
          tauriReady = granted !== false;
          var muted = isDesktopNotifyMuted();
          if (!tauriReady) {
            statusEl.textContent = ru ? "Не настроено" : "Not enabled";
            statusEl.className = "meta-chip";
            btn.disabled = false;
            btn.textContent = ru ? "Разрешить уведомления" : "Enable notifications";
            if (testBtn) testBtn.hidden = true;
          } else if (!muted) {
            statusEl.textContent = ru ? "Включено (Desktop)" : "Enabled (Desktop)";
            statusEl.className = "status-pill status-success";
            btn.disabled = false;
            btn.textContent = ru ? "Выключить" : "Mute";
            if (testBtn) testBtn.hidden = false;
          } else {
            statusEl.textContent = ru ? "Приостановлено" : "Muted";
            statusEl.className = "meta-chip";
            btn.disabled = false;
            btn.textContent = ru ? "Включить" : "Enable";
            if (testBtn) testBtn.hidden = true;
          }
        }).catch(function () {
          tauriBlockedLegacy = true;
          tauriReady = false;
          statusEl.textContent = ru ? "Обновите AKES Desktop" : "Update AKES Desktop";
          statusEl.className = "status-pill status-danger";
          btn.disabled = true;
          btn.textContent = ru ? "Servers → Check Desktop Update…" : "Servers → Check Desktop Update…";
          if (testBtn) testBtn.hidden = true;
        });
        return;
      }

      if (window.isSecureContext === false) {
        statusEl.textContent = ru ? "Нужен HTTPS или AKES Desktop" : "Requires HTTPS or AKES Desktop";
        statusEl.className = "status-pill status-danger";
        btn.disabled = true;
        btn.textContent = ru ? "Браузер блокирует HTTP" : "Blocked on plain HTTP";
        if (testBtn) testBtn.hidden = true;
        return;
      }

      var supported = typeof window !== "undefined" && ("Notification" in window);
      if (!supported) {
        statusEl.textContent = ru ? "Не поддерживается" : "Unsupported";
        statusEl.className = "meta-chip";
        btn.disabled = true;
        if (testBtn) testBtn.hidden = true;
        return;
      }
      var perm = Notification.permission;
      var muted = isDesktopNotifyMuted();
      if (perm === "denied") {
        statusEl.textContent = ru ? "Заблокировано в браузере" : "Blocked in browser";
        statusEl.className = "status-pill status-danger";
        btn.disabled = true;
        btn.textContent = ru ? "Разрешите в настройках сайта" : "Allow in browser settings";
        if (testBtn) testBtn.hidden = true;
      } else if (perm === "granted" && !muted) {
        statusEl.textContent = ru ? "Включено" : "Enabled";
        statusEl.className = "status-pill status-success";
        btn.disabled = false;
        btn.textContent = ru ? "Выключить" : "Mute";
        if (testBtn) testBtn.hidden = false;
      } else if (perm === "granted" && muted) {
        statusEl.textContent = ru ? "Приостановлено" : "Muted";
        statusEl.className = "meta-chip";
        btn.disabled = false;
        btn.textContent = ru ? "Включить" : "Enable";
        if (testBtn) testBtn.hidden = true;
      } else {
        statusEl.textContent = ru ? "Не настроено" : "Not enabled";
        statusEl.className = "meta-chip";
        btn.disabled = false;
        btn.textContent = ru ? "Разрешить уведомления" : "Enable notifications";
        if (testBtn) testBtn.hidden = true;
      }
    }

    if (!btn.dataset.bound) {
      btn.dataset.bound = "1";
      btn.addEventListener("click", function () {
        var tauriInvoke = getTauriNotifyInvoke();
        if (tauriInvoke) {
          if (tauriBlockedLegacy) return;
          if (tauriReady) {
            setDesktopNotifyMuted(!isDesktopNotifyMuted());
            syncState();
            uiToast(isDesktopNotifyMuted()
              ? (ru ? "Уведомления рабочего стола отключены" : "Desktop notifications muted")
              : (ru ? "Уведомления рабочего стола включены" : "Desktop notifications enabled"), "info");
            return;
          }
          tauriInvoke("plugin:notification|request_permission").then(function (state) {
            if (state === "granted") {
              setDesktopNotifyMuted(false);
              uiToast(ru ? "Системные уведомления включены" : "Desktop notifications enabled", "success");
            } else {
              uiToast(ru ? "Разрешите уведомления для AKES в Системных настройках macOS" : "Allow AKES notifications in OS settings", "error");
            }
            syncState();
          }).catch(function () { syncState(); });
          return;
        }
        if (!("Notification" in window)) return;
        if (Notification.permission === "granted") {
          setDesktopNotifyMuted(!isDesktopNotifyMuted());
          syncState();
          uiToast(isDesktopNotifyMuted()
            ? (ru ? "Уведомления рабочего стола отключены" : "Desktop notifications muted")
            : (ru ? "Уведомления рабочего стола включены" : "Desktop notifications enabled"), "info");
          return;
        }
        var handled = false;
        function onPerm(perm) {
          if (handled) return;
          handled = true;
          if (perm === "granted") {
            setDesktopNotifyMuted(false);
            uiToast(ru ? "Системные уведомления включены" : "Desktop notifications enabled", "success");
          } else if (perm === "denied") {
            uiToast(ru ? "Браузер запретил уведомления для этого сайта" : "Browser blocked notifications for this site", "error");
          }
          syncState();
        }
        try {
          var p = Notification.requestPermission(onPerm);
          if (p && typeof p.then === "function") {
            p.then(onPerm).catch(function () {});
          }
        } catch (_) {}
      });
    }
    if (testBtn && !testBtn.dataset.bound) {
      testBtn.dataset.bound = "1";
      testBtn.addEventListener("click", function () {
        sendDesktopNotification(
          ru ? "AKES · Проверка уведомлений" : "AKES · Notification check",
          ru ? "Когда вкладка свёрнута или неактивна, ответы ИИ будут приходить сюда." : "When this tab is unfocused, finished AI replies will appear here.",
          "akes-test",
          true
        );
      });
    }
    syncState();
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

  var pageCleanups = [];
  function registerCleanup(fn) {
    if (typeof fn === "function") pageCleanups.push(fn);
  }
  function runPageCleanups() {
    while (pageCleanups.length) {
      try { pageCleanups.pop()(); } catch (_) {}
    }
  }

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
        if (form.requestSubmit) {
          form.requestSubmit();
        } else {
          form.submit();
        }
      }
    });
  });

  // Register minimal static-only PWA service worker (skip inside native Tauri desktop WebView)
  if ("serviceWorker" in navigator && !window.__TAURI_INTERNALS__ && !window.__TAURI__) {
    navigator.serviceWorker.register("/sw.js").catch(function () {});
  }

  function setSidebarOpen(open) {
    var sb = document.getElementById("akes-sidebar");
    var bd = document.getElementById("akes-sidebar-backdrop");
    if (!sb) return;

    sb.classList.toggle("open", open);
    if (bd) {
      if (open) {
        if (bd._akesBackdropHideTimer) {
          window.clearTimeout(bd._akesBackdropHideTimer);
          bd._akesBackdropHideTimer = null;
        }
        if (bd._akesBackdropTransitionEnd) {
          bd.removeEventListener("transitionend", bd._akesBackdropTransitionEnd);
          bd._akesBackdropTransitionEnd = null;
        }
        bd.hidden = false;
        // Commit the visible, transparent state before starting the opacity transition.
        void bd.offsetWidth;
        bd.classList.add("open");
      } else {
        var wasOpen = bd.classList.contains("open");
        bd.classList.remove("open");
        if (wasOpen) {
          var finishBackdropClose = function (event) {
            if (event && (event.target !== bd || event.propertyName !== "opacity")) return;
            if (bd.classList.contains("open")) return;
            if (bd._akesBackdropHideTimer) {
              window.clearTimeout(bd._akesBackdropHideTimer);
              bd._akesBackdropHideTimer = null;
            }
            bd.removeEventListener("transitionend", finishBackdropClose);
            bd._akesBackdropTransitionEnd = null;
            bd.hidden = true;
          };
          bd._akesBackdropTransitionEnd = finishBackdropClose;
          bd.addEventListener("transitionend", finishBackdropClose);
          // Fallback for browsers that do not dispatch transitionend (or when transitions are disabled).
          bd._akesBackdropHideTimer = window.setTimeout(finishBackdropClose, 280);
        } else if (!bd._akesBackdropHideTimer) {
          bd.hidden = true;
        }
      }
    }

    document.body.classList.toggle("sidebar-open", open);
    var toggle = document.getElementById("akes-sidebar-toggle");
    if (toggle) {
      var expanded = window.innerWidth <= 820 ? open : sb.getAttribute("data-sidebar-collapsed") !== "true";
      toggle.setAttribute("aria-expanded", expanded ? "true" : "false");
    }
  }

  window.akesOpenSidebar = function () {
    setSidebarOpen(true);
  };

  window.akesCloseSidebar = function () {
    setSidebarOpen(false);
  };

  window.akesToggleSidebar = function () {
    var sb = document.getElementById("akes-sidebar");
    if (!sb) return;
    setSidebarOpen(!sb.classList.contains("open"));
  };

  document.addEventListener("keydown", function (evt) {
    if (evt.key === "Escape" && window.innerWidth <= 820) {
      setSidebarOpen(false);
    }
  });

  document.addEventListener("click", function (evt) {
    var mobCopy = evt.target.closest("[data-mobile-copy-conv]");
    if (mobCopy) {
      var desktopCopy = document.getElementById("akes-copy-conv-btn");
      if (desktopCopy) desktopCopy.click();
    }
  });

  (function initMobileSidebarSwipe() {
    var startX = 0;
    var startY = 0;
    var ignoreSwipe = true;

    function shouldIgnoreTouch(target) {
      if (!target || !target.closest) return true;
      if (target.closest("table, pre, .chat-topbar, input, textarea, select, [contenteditable]")) return true;
      var el = target;
      while (el && el !== document.body) {
        if (el.classList && (el.classList.contains("main-area") || el.classList.contains("sidebar") || el.classList.contains("sidebar-backdrop"))) break;
        if (el.scrollWidth > el.clientWidth + 4) {
          var ov = window.getComputedStyle(el).overflowX;
          if (ov === "auto" || ov === "scroll") return true;
        }
        el = el.parentElement;
      }
      return false;
    }

    document.addEventListener("touchstart", function (evt) {
      if (window.innerWidth > 820 || !evt.touches || evt.touches.length !== 1) {
        ignoreSwipe = true;
        return;
      }
      var t = evt.touches[0];
      startX = t.clientX;
      startY = t.clientY;
      ignoreSwipe = shouldIgnoreTouch(evt.target);
    }, { passive: true });

    document.addEventListener("touchend", function (evt) {
      if (ignoreSwipe || window.innerWidth > 820 || !evt.changedTouches || evt.changedTouches.length !== 1) return;
      var t = evt.changedTouches[0];
      var dx = t.clientX - startX;
      var dy = t.clientY - startY;
      if (Math.abs(dx) <= Math.abs(dy) * 1.6) return;
      var sb = document.getElementById("akes-sidebar");
      var isOpen = sb && sb.classList.contains("open");
      if (!isOpen && dx > 56) {
        window.akesOpenSidebar();
      } else if (isOpen && dx < -56) {
        window.akesCloseSidebar();
      }
    }, { passive: true });
  })();

  (function initSidebarListView() {
    var storageKey = "akes_sidebar_list_view";
    function apply(view, persist) {
      if (view !== "tasks" && view !== "chats") {
        try { view = localStorage.getItem(storageKey) || "chats"; } catch (_) { view = "chats"; }
      }
      document.querySelectorAll("[data-sidebar-list-view]").forEach(function (button) {
        var selected = button.getAttribute("data-sidebar-list-view") === view;
        button.setAttribute("aria-selected", selected ? "true" : "false");
        button.classList.toggle("active", selected);
      });
      document.querySelectorAll("[data-sidebar-list-panel]").forEach(function (panel) {
        panel.hidden = panel.getAttribute("data-sidebar-list-panel") !== view;
      });
      if (persist) {
        try { localStorage.setItem(storageKey, view); } catch (_) {}
      }
    }
    window.akesApplySidebarListView = function () { apply(null, false); };
    apply(null, false);
    document.addEventListener("click", function (evt) {
      var button = evt.target.closest("[data-sidebar-list-view]");
      if (button) apply(button.getAttribute("data-sidebar-list-view"), true);
    });
  })();

  (function initMobileSidebarAutoClose() {
    var sb = document.getElementById("akes-sidebar");
    if (!sb) return;
    window.addEventListener("resize", function () {
      if (window.innerWidth > 820) setSidebarOpen(false);
    });
    sb.addEventListener("click", function (evt) {
      if (window.innerWidth <= 820 && evt.target.closest("a.nav-link, a.history-item, .panel-row, [data-settings-tab], [data-sidebar-close]")) {
        setSidebarOpen(false);
      }
    });
  })();

  (function initDesktopSidebarCollapse() {
    var sb = document.getElementById("akes-sidebar");
    if (!sb) return;
    function applyCollapsed(collapsed) {
      sb.setAttribute("data-sidebar-collapsed", collapsed ? "true" : "false");
      var shell = document.querySelector(".app-shell");
      if (shell) shell.setAttribute("data-sidebar-collapsed", collapsed ? "true" : "false");
      var btn = document.getElementById("akes-sidebar-toggle");
      if (btn) {
        var expanded = window.innerWidth <= 820 ? sb.classList.contains("open") : !collapsed;
        btn.setAttribute("aria-expanded", expanded ? "true" : "false");
        btn.setAttribute("aria-label", collapsed ? (isRU() ? "Развернуть панель" : "Expand panel") : (isRU() ? "Свернуть панель" : "Collapse panel"));
      }
      var logo = sb.querySelector("[data-sidebar-logo]");
      if (logo) {
        var ru = isRU();
        var label = collapsed
          ? (ru ? "Развернуть меню" : "Expand menu")
          : (ru ? "На главную" : "Go to home");
        logo.setAttribute("aria-label", label);
        logo.title = label;
      }
    }
    var saved = false;
    try {
      saved = localStorage.getItem("akes_sidebar_collapsed") === "true";
    } catch (_) {}
    applyCollapsed(saved);

    document.addEventListener("click", function (evt) {
      var collapsed = sb.getAttribute("data-sidebar-collapsed") === "true";
      var toggle = evt.target.closest("#akes-sidebar-toggle");
      if (!toggle) return;
      if (window.innerWidth <= 820) {
        window.akesToggleSidebar();
        return;
      }
      var next = !collapsed;
      applyCollapsed(next);
      try {
        localStorage.setItem("akes_sidebar_collapsed", next ? "true" : "false");
      } catch (_) {}
    });
  })();

  // Right inspector: collapsible desktop pane, mobile bottom sheet, and live diff loader.
  (function initInspectorPanel() {
    var insp = document.getElementById("akes-inspector");
    if (!insp) return;
    var shell = document.querySelector(".app-shell");
    var backdrop = document.getElementById("akes-inspector-backdrop");
    var mobileMedia = window.matchMedia ? window.matchMedia("(max-width: 820px)") : null;

    function isMobile() { return window.innerWidth <= 820; }

    function isCollapsed() { return insp.getAttribute("data-inspector-collapsed") === "true"; }

    function applyCollapsed(collapsed, persist) {
      insp.setAttribute("data-inspector-collapsed", collapsed ? "true" : "false");
      if (shell) shell.setAttribute("data-inspector-collapsed", collapsed ? "true" : "false");
      var btn = document.getElementById("akes-inspector-toggle");
      if (btn) btn.setAttribute("aria-expanded", collapsed ? "false" : "true");
      if (persist) {
        try { localStorage.setItem("akes_inspector_collapsed", collapsed ? "true" : "false"); } catch (_) {}
      }
      if (!collapsed) setOpen(false);
    }

    function setOpen(open) {
      insp.classList.toggle("is-open", open);
      if (backdrop) backdrop.classList.toggle("open", open);
      document.body.classList.toggle("inspector-open", open);
      var btn = document.getElementById("akes-inspector-toggle");
      if (btn && isMobile()) btn.setAttribute("aria-expanded", open ? "true" : "false");
    }

    var savedRaw = null;
    var saved = false;
    try { savedRaw = localStorage.getItem("akes_inspector_collapsed"); saved = savedRaw === "true"; } catch (_) {}
    var autoCollapse = !isMobile() && window.innerWidth <= 1180 && savedRaw === null;
    applyCollapsed(isMobile() ? true : (autoCollapse || saved), false);
    if (isMobile()) setOpen(false);

    if (mobileMedia) {
      var onMedia = function () {
        if (isMobile()) {
          insp.setAttribute("data-inspector-collapsed", "true");
          setOpen(false);
        } else {
          setOpen(false);
          applyCollapsed(false, false);
        }
      };
      if (mobileMedia.addEventListener) mobileMedia.addEventListener("change", onMedia);
      else if (mobileMedia.addListener) mobileMedia.addListener(onMedia);
    }

    function loadDiff(url, label) {
      var view = document.querySelector("[data-inspector-diff-view]");
      var fileEl = document.querySelector("[data-inspector-diff-file]");
      if (!view || !url) return;
      if (fileEl) fileEl.textContent = label || url;
      view.textContent = "";
      var loading = document.createElement("p");
      loading.className = "inspector-empty";
      loading.textContent = isRU() ? "Загрузка диффа…" : "Loading diff…";
      view.appendChild(loading);
      fetch(url, { credentials: "same-origin", cache: "no-store", headers: { "X-Requested-With": "akes-inspector" } })
        .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.text(); })
        .then(function (text) {
          view.textContent = "";
          var pre = document.createElement("pre");
          pre.className = "diff-view";
          var lines = String(text || "").replace(/\r\n/g, "\n").split("\n");
          for (var i = 0; i < lines.length; i++) {
            var raw = lines[i];
            var row = document.createElement("div");
            var cls = "diff-line";
            if (raw.indexOf("+++") === 0 || raw.indexOf("---") === 0 || raw.indexOf("diff --git") === 0 || raw.indexOf("index ") === 0) {
              cls += " is-meta";
            } else if (raw.charAt(0) === "+") {
              cls += " is-add";
            } else if (raw.charAt(0) === "-") {
              cls += " is-del";
            }
            row.className = cls;
            var no = document.createElement("span");
            no.className = "diff-line-no";
            no.textContent = String(i + 1);
            var code = document.createElement("span");
            code.className = "diff-line-code";
            code.textContent = raw || " ";
            row.appendChild(no);
            row.appendChild(code);
            pre.appendChild(row);
          }
          view.appendChild(pre);
        })
        .catch(function (err) {
          view.textContent = "";
          var p = document.createElement("p");
          p.className = "inspector-empty";
          p.textContent = (isRU() ? "Не удалось загрузить дифф: " : "Could not load diff: ") + (err ? err.message : "failed");
          view.appendChild(p);
        });
    }
    window.akesLoadInspectorDiff = loadDiff;
    window.akesCloseInspector = function () {
      if (isMobile()) setOpen(false);
      else applyCollapsed(true, true);
    };

    document.addEventListener("click", function (evt) {
      if (evt.target.closest("#akes-inspector-toggle")) {
        evt.preventDefault();
        if (isMobile()) {
          setOpen(!insp.classList.contains("is-open"));
        } else {
          applyCollapsed(!isCollapsed(), true);
        }
        return;
      }
      if (evt.target.closest("[data-inspector-close]")) {
        if (isMobile()) setOpen(false);
        else applyCollapsed(true, true);
        return;
      }
      var diffBtn = evt.target.closest("[data-inspector-diff]");
      if (diffBtn) {
        evt.preventDefault();
        loadDiff(diffBtn.getAttribute("data-inspector-diff"), diffBtn.getAttribute("data-inspector-label") || "");
        if (isMobile()) setOpen(true);
        else applyCollapsed(false, true);
        return;
      }
    });

    document.addEventListener("keydown", function (evt) {
      if (evt.key === "Escape" && isMobile() && insp.classList.contains("is-open")) setOpen(false);
    });
  })();

  // Keep the panel, inspector and active-nav state in sync during PJAX navigation.
  window.akesSyncShellRegions = function (doc, targetUrl) {
    var curSidebar = document.getElementById("akes-sidebar");
    var nextSidebar = doc ? doc.getElementById("akes-sidebar") : null;
    if (curSidebar && nextSidebar) {
      var curBody = curSidebar.querySelector("[data-panel-body]");
      var nextBody = nextSidebar.querySelector("[data-panel-body]");
      if (curBody && nextBody) {
        var curHist = curBody.querySelector(".sidebar-history");
        var curScroll = curHist ? curHist.scrollTop : 0;
        var curBodyScroll = curBody.scrollTop;
        curBody.innerHTML = nextBody.innerHTML;
        if (window.akesApplySidebarListView) window.akesApplySidebarListView();
        var nextHist = curBody.querySelector(".sidebar-history");
        if (nextHist) nextHist.scrollTop = curScroll;
        curBody.scrollTop = curBodyScroll;
      }
      var curTitle = curSidebar.querySelector(".panel-title");
      var nextTitle = nextSidebar.querySelector(".panel-title");
      if (curTitle && nextTitle) curTitle.innerHTML = nextTitle.innerHTML;
      var collapsed = curSidebar.getAttribute("data-sidebar-collapsed") || "false";
      var shellEl = document.querySelector(".app-shell");
      if (shellEl) shellEl.setAttribute("data-sidebar-collapsed", collapsed);
    }

    var curInsp = document.getElementById("akes-inspector");
    var nextInsp = doc ? doc.getElementById("akes-inspector") : null;
    if (curInsp && nextInsp) {
      var wasOpen = curInsp.classList.contains("is-open");
      var collapsedInsp = curInsp.getAttribute("data-inspector-collapsed") || "false";
      curInsp.innerHTML = nextInsp.innerHTML;
      curInsp.setAttribute("data-inspector-collapsed", collapsedInsp);
      if (wasOpen) curInsp.classList.add("is-open");
    }

    var curShell = document.querySelector(".app-shell");
    var nextShell = doc ? doc.querySelector(".app-shell") : null;
    if (curShell && nextShell) {
      var nav = nextShell.getAttribute("data-active-nav");
      if (nav) curShell.setAttribute("data-active-nav", nav);
    }
    var sideToggle = document.getElementById("akes-sidebar-toggle");
    if (sideToggle && curSidebar) {
      var sidebarExpanded = window.innerWidth <= 820
        ? curSidebar.classList.contains("open")
        : curSidebar.getAttribute("data-sidebar-collapsed") !== "true";
      sideToggle.setAttribute("aria-expanded", sidebarExpanded ? "true" : "false");
    }
    var inspToggle = document.getElementById("akes-inspector-toggle");
    if (inspToggle && curInsp) {
      inspToggle.setAttribute("aria-expanded", curInsp.getAttribute("data-inspector-collapsed") === "true" ? "false" : "true");
    }
  };

  (function initCommandPalette() {
    var overlay = document.getElementById("akes-command-palette");
    var input = document.getElementById("akes-command-query");
    var results = document.getElementById("akes-command-results");
    if (!overlay || !input || !results) return;

    var activeIndex = -1;
    var returnFocus = null;
    var ru = isRU();

    function collectCommands() {
      var items = [];
      document.querySelectorAll("#akes-sidebar .nav-link[href]").forEach(function (link) {
        if (!link.getClientRects().length) return;
        var label = (link.textContent || "").trim() || link.getAttribute("aria-label") || link.getAttribute("title") || "";
        if (!label) return;
        items.push({
          label: label,
          detail: link.hasAttribute("data-new-chat") ? (ru ? "Начать с чистого контекста" : "Start with a clean context") : (link.getAttribute("href") || ""),
          keywords: label + " " + (link.getAttribute("href") || "") + (link.hasAttribute("data-new-chat") ? " chat create new conversation диалог чат создать" : ""),
          run: function () {
            if (link.hasAttribute("data-new-chat")) navigateTo("/", { syncSidebar: true });
            else window.location.assign(link.href);
          }
        });
      });
      [
        { href: "/settings", label: ru ? "Настройки" : "Settings", keywords: "settings preferences настройки" },
        { href: "/account", label: ru ? "Аккаунт" : "Account", keywords: "account profile пароль профиль" },
        { href: "/onboarding", label: ru ? "Первоначальная настройка" : "Setup", keywords: "setup onboarding настройка" },
        { href: "/about", label: ru ? "О приложении" : "About", keywords: "about version о приложении" }
      ].forEach(function (page) {
        items.push({
          label: page.label,
          detail: page.href,
          keywords: page.keywords,
          run: function () { window.location.assign(page.href); }
        });
      });
      if (overlay.getAttribute("data-command-is-admin") === "true") {
        items.push({
          label: ru ? "Администрирование" : "Admin",
          detail: "/admin",
          keywords: "admin administration админ администрирование",
          run: function () { window.location.assign("/admin"); }
        });
      }
      var searchText = (input.value || "").trim();
      if (searchText) {
        items.push({
          label: (ru ? "Искать проекты: " : "Search projects: ") + searchText,
          detail: "/projects",
          keywords: "projects project поиск проекты проект",
          run: function () { window.location.assign("/projects?q=" + encodeURIComponent(searchText)); }
        });
        items.push({
          label: (ru ? "Искать задачи: " : "Search tasks: ") + searchText,
          detail: "/tasks",
          keywords: "tasks task поиск задачи задача",
          run: function () { window.location.assign("/tasks?q=" + encodeURIComponent(searchText)); }
        });
      }
      document.querySelectorAll(".sidebar-history a.history-item[href], .panel-list a.panel-row[href]").forEach(function (link) {
        var label = (link.textContent || "").trim();
        if (!label) return;
        items.push({
          label: label,
          detail: ru ? "Недавний диалог" : "Recent conversation",
          keywords: label + " conversation chat диалог",
          run: function () { window.location.assign(link.href); }
        });
      });
      document.querySelectorAll("#akes-project-wrap [data-project-opt]").forEach(function (option) {
        var label = (option.getAttribute("data-project-label") || "").trim();
        if (!label) return;
        items.push({
          label: label,
          detail: ru ? "Выбрать проект для диалога" : "Select project for this conversation",
          keywords: label + " project проект",
          run: function () { option.click(); }
        });
      });
      document.querySelectorAll(".projects-page .list-stack .card strong").forEach(function (projectName) {
        var label = (projectName.textContent || "").trim();
        if (!label) return;
        items.push({
          label: label,
          detail: ru ? "Найти проект в списке" : "Find project in registry",
          keywords: label + " project проект",
          run: function () { window.location.assign("/projects?q=" + encodeURIComponent(label)); }
        });
      });
      document.querySelectorAll(".tasks-page [data-command-task]").forEach(function (taskCard) {
        var title = taskCard.querySelector("strong");
        var label = title ? title.textContent.trim() : "";
        if (!label) return;
        items.push({
          label: label,
          detail: ru ? "Задача" : "Task",
          keywords: label + " " + taskCard.textContent + " task задача",
          run: function () {
            if (window.location.pathname === "/tasks") {
              taskCard.scrollIntoView({ behavior: "smooth", block: "center" });
              taskCard.classList.add("command-target-highlight");
              setTimeout(function () { taskCard.classList.remove("command-target-highlight"); }, 1500);
            } else {
              window.location.assign("/tasks#akes-task-" + encodeURIComponent(taskCard.getAttribute("data-command-task")));
            }
          }
        });
      });
      return items;
    }

    function choose(index) {
      var options = results.querySelectorAll("[role=option]");
      if (!options.length) { activeIndex = -1; input.removeAttribute("aria-activedescendant"); return; }
      activeIndex = Math.max(0, Math.min(index, options.length - 1));
      options.forEach(function (option, i) {
        option.setAttribute("aria-selected", i === activeIndex ? "true" : "false");
      });
      input.setAttribute("aria-activedescendant", options[activeIndex].id);
      options[activeIndex].scrollIntoView({ block: "nearest" });
    }

    function render() {
      ru = isRU();
      var query = (input.value || "").trim().toLocaleLowerCase();
      var matches = collectCommands().filter(function (item) {
        return !query || (item.label + " " + item.detail + " " + item.keywords).toLocaleLowerCase().includes(query);
      }).slice(0, 14);
      results.replaceChildren();
      activeIndex = -1;
      input.removeAttribute("aria-activedescendant");
      if (!matches.length) {
        var empty = document.createElement("p");
        empty.className = "command-palette-empty";
        empty.textContent = ru ? "Ничего не найдено" : "No matching destination";
        results.appendChild(empty);
        return;
      }
      matches.forEach(function (item, index) {
        var option = document.createElement("button");
        option.type = "button";
        option.id = "akes-command-option-" + index;
        option.className = "command-palette-option";
        option.setAttribute("role", "option");
        option.setAttribute("aria-selected", "false");
        var copy = document.createElement("span");
        copy.className = "command-palette-option-copy";
        var title = document.createElement("strong");
        title.textContent = item.label;
        var detail = document.createElement("small");
        detail.textContent = item.detail;
        copy.appendChild(title);
        copy.appendChild(detail);
        var enter = document.createElement("kbd");
        enter.textContent = "↵";
        option.appendChild(copy);
        option.appendChild(enter);
        option.addEventListener("mouseenter", function () { choose(index); });
        option.addEventListener("click", function () { close(); item.run(); });
        results.appendChild(option);
      });
      choose(0);
    }

    function open() {
      returnFocus = document.activeElement;
      if (window.innerWidth <= 820) {
        if (returnFocus && returnFocus.closest && returnFocus.closest(".sidebar")) {
          returnFocus = document.querySelector(".workspace-header [data-command-open], .mobile-header [data-command-open]") || returnFocus;
        }
        if (window.akesCloseSidebar) window.akesCloseSidebar();
      }
      overlay.hidden = false;
      document.body.classList.add("command-palette-open");
      input.value = "";
      render();
      input.focus();
    }

    function close() {
      if (overlay.hidden) return;
      overlay.hidden = true;
      document.body.classList.remove("command-palette-open");
      input.removeAttribute("aria-activedescendant");
      if (returnFocus && typeof returnFocus.focus === "function") returnFocus.focus();
    }

    document.addEventListener("click", function (evt) {
      if (evt.target.closest("[data-command-open]")) { evt.preventDefault(); open(); }
    });
    document.addEventListener("keydown", function (evt) {
      if ((evt.metaKey || evt.ctrlKey) && evt.key.toLowerCase() === "k") {
        evt.preventDefault();
        if (overlay.hidden) open(); else close();
        return;
      }
      if (overlay.hidden) return;
      if (evt.key === "Escape") { evt.preventDefault(); close(); }
      else if (evt.target === input && evt.key === "ArrowDown") { evt.preventDefault(); choose(activeIndex + 1); }
      else if (evt.target === input && evt.key === "ArrowUp") { evt.preventDefault(); choose(activeIndex - 1); }
      else if (evt.target === input && evt.key === "Enter" && activeIndex >= 0) {
        evt.preventDefault();
        var option = results.querySelectorAll("[role=option]")[activeIndex];
        if (option) option.click();
      }
      else if (evt.key === "Tab") {
        var focusable = overlay.querySelectorAll("input, button:not([disabled])");
        if (!focusable.length) return;
        var first = focusable[0];
        var last = focusable[focusable.length - 1];
        if (evt.shiftKey && document.activeElement === first) { evt.preventDefault(); last.focus(); }
        else if (!evt.shiftKey && document.activeElement === last) { evt.preventDefault(); first.focus(); }
      }
    });
    input.addEventListener("input", render);
    overlay.addEventListener("click", function (evt) { if (evt.target === overlay) close(); });
  })();

  (function defineRuntimeStatusLoader() {
    var cachedStatus = null;
    var cachedAt = 0;
    var pendingStatus = null;
    function applyStatus(chip, data) {
      var label = chip.querySelector("[data-runtime-status-label]");
      var verified = Boolean(data && data.sandbox_verified);
      var backend = data && data.sandbox_backend ? String(data.sandbox_backend) : "unknown";
      chip.classList.toggle("is-verified", verified);
      chip.classList.toggle("is-unverified", !verified);
      chip.title = isRU()
        ? "Изоляция локального выполнения кода: " + (verified ? "проверена" : "не подтверждена") + " · " + backend
        : "Local code execution isolation: " + (verified ? "verified" : "not verified") + " · " + backend;
      if (label) label.textContent = isRU()
        ? (verified ? "Sandbox · защищён" : "Sandbox · не проверен")
        : (verified ? "Sandbox · verified" : "Sandbox · unverified");
      chip.hidden = false;
    }
    window.akesRefreshRuntimeStatus = function () {
      var chip = document.querySelector("[data-runtime-status]");
      if (!chip) return;
      if (cachedStatus && Date.now() - cachedAt < 60000) { applyStatus(chip, cachedStatus); return; }
      if (!pendingStatus) {
        pendingStatus = fetch("/api/capabilities", { credentials: "same-origin", cache: "no-store" })
          .then(function (response) { if (!response.ok) throw new Error("capabilities unavailable"); return response.json(); })
          .then(function (data) { cachedStatus = data; cachedAt = Date.now(); return data; })
          .finally(function () { pendingStatus = null; });
      }
      pendingStatus.then(function (data) { applyStatus(chip, data); }).catch(function () {
        chip.classList.add("is-unverified");
        chip.title = isRU() ? "Не удалось получить статус sandbox" : "Sandbox status unavailable";
        var label = chip.querySelector("[data-runtime-status-label]");
        if (label) label.textContent = isRU() ? "Sandbox · статус недоступен" : "Sandbox · status unavailable";
        chip.hidden = false;
      });
    };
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
      var isChatView = Boolean(document.querySelector(".chat-main"));
      if (!isChatView) {
        root.classList.remove("keyboard-open");
        root.style.removeProperty("--app-vh");
        return;
      }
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
      if (document.querySelector(".chat-main") && root.classList.contains("keyboard-open") && (window.scrollY !== 0 || vv.offsetTop !== 0)) {
        window.scrollTo(0, 0);
      }
    });
    document.addEventListener("focusin", function (evt) {
      if (evt.target && evt.target.id === "akes-chat-input") {
        setTimeout(function () {
          sync();
          if (document.querySelector(".chat-main") && root.classList.contains("keyboard-open")) {
            window.scrollTo(0, 0);
            var chatPage = document.getElementById("akes-messages");
            if (chatPage) chatPage.scrollTop = chatPage.scrollHeight;
          }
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

  function escapeAttr(str) {
    return escapeHTML(String(str == null ? "" : str));
  }

  var ICON_COPY = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="14" x="8" y="8" rx="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/></svg>';
  var ICON_CHECK = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';
  var ICON_EDIT = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>';
  var ICON_RETRY = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/></svg>';
  var ICON_DEL = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/></svg>';

  function tryRenderAdaptiveComponent(lang, raw, idScope, blockIndex) {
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

      function formatAxisVal(v) {
        if (v >= 1000000) return (v / 1000000).toFixed(1).replace(/\.0$/, "") + "M";
        if (v >= 1000) return (v / 1000).toFixed(1).replace(/\.0$/, "") + "k";
        return String(Math.round(v * 10) / 10);
      }

      var svgW = 440;
      var svgH = 160;
      var padLeft = 42;
      var padBottom = 26;
      var padTop = 14;
      var padRight = 16;
      var plotW = svgW - padLeft - padRight;
      var plotH = svgH - padTop - padBottom;
      var gradPrefix = "cg_" + (idScope || "static") + "_" + (Number.isFinite(blockIndex) ? blockIndex : 0) + "_";

      var defs = "<defs>";
      series.forEach(function (s, si) {
        var color = s.color || colors[si % colors.length];
        defs += '<linearGradient id="' + gradPrefix + si + '" x1="0" y1="0" x2="0" y2="1">' +
          '<stop offset="0%" stop-color="' + color + '" stop-opacity="0.26"/>' +
          '<stop offset="100%" stop-color="' + color + '" stop-opacity="0.01"/>' +
          "</linearGradient>";
      });
      defs += "</defs>";

      var svg = '<svg class="adaptive-chart-svg" viewBox="0 0 ' + svgW + ' ' + svgH + '">' + defs;
      // Gridlines
      for (var gi = 0; gi <= 4; gi++) {
        var gy = padTop + (plotH * gi) / 4;
        var gVal = maxVal - (maxVal * gi) / 4;
        svg += '<line x1="' + padLeft + '" y1="' + gy + '" x2="' + (svgW - padRight) + '" y2="' + gy + '" stroke="var(--border)" stroke-dasharray="2,3" />';
        svg += '<text x="' + (padLeft - 6) + '" y="' + (gy + 3) + '" font-size="9" fill="var(--muted-foreground)" text-anchor="end">' + formatAxisVal(gVal) + '</text>';
      }

      var numPts = labels.length;
      var isBar = type === "bar_chart" || obj.kind === "bar";
      var stepX = numPts > 1 ? (plotW / (numPts - 1)) : 0;

      // X-axis labels
      labels.forEach(function (lbl, li) {
        var lx = isBar
          ? (padLeft + (plotW / numPts) * (li + 0.5))
          : (numPts > 1 ? (padLeft + li * stepX) : (padLeft + plotW / 2));
        svg += '<text x="' + lx + '" y="' + (svgH - 8) + '" font-size="9" fill="var(--muted-foreground)" text-anchor="middle">' + escapeHTML(String(lbl)) + '</text>';
      });

      var legendHtml = '<div class="adaptive-chart-legend">';
      var chPlain = [obj.title || "График"];

      series.forEach(function (s, si) {
        var color = s.color || colors[si % colors.length];
        var sName = escapeHTML(String(s.name || "Series " + (si + 1)));
        legendHtml += '<div class="adaptive-chart-legend-item"><span class="adaptive-chart-chip" style="background:' + color + '"></span><span>' + sName + '</span></div>';

        var pts = [];
        var coordPts = [];
        (s.data || []).forEach(function (val, di) {
          var vx = numPts > 1 ? (padLeft + di * stepX) : (padLeft + plotW / 2);
          var vy = padTop + plotH - (Math.max(0, Number(val)) / maxVal) * plotH;
          pts.push(vx + "," + vy);
          coordPts.push({ x: vx, y: vy, val: val });
          chPlain.push(sName + " (" + labels[di] + "): " + val + (s.unit || ""));
        });

        if (isBar) {
          var slotW = plotW / Math.max(1, numPts);
          var barW = Math.max(6, Math.min(34, (slotW * 0.68) / Math.max(1, series.length)));
          var totalGroupW = series.length * barW + Math.max(0, series.length - 1) * 3;
          (s.data || []).forEach(function (val, di) {
            var centerX = padLeft + slotW * (di + 0.5);
            var bx = centerX - totalGroupW / 2 + si * (barW + 3);
            var bH = (Math.max(0, Number(val)) / maxVal) * plotH;
            var by = padTop + plotH - bH;
            svg += '<rect x="' + bx + '" y="' + by + '" width="' + barW + '" height="' + bH + '" fill="' + color + '" rx="4"><title>' + sName + ' (' + labels[di] + '): ' + val + '</title></rect>';
          });
        } else {
          if (coordPts.length > 1) {
            var baseLine = padTop + plotH;
            var areaPts = coordPts[0].x + "," + baseLine + " " + pts.join(" ") + " " + coordPts[coordPts.length - 1].x + "," + baseLine;
            svg += '<polygon points="' + areaPts + '" fill="url(#' + gradPrefix + si + ')" />';
            svg += '<polyline fill="none" stroke="' + color + '" stroke-width="2.2" points="' + pts.join(" ") + '" stroke-linecap="round" stroke-linejoin="round" />';
          }
          coordPts.forEach(function (pt, di) {
            svg += '<circle cx="' + pt.x + '" cy="' + pt.y + '" r="3.4" fill="' + color + '" stroke="var(--card)" stroke-width="1.2"><title>' + sName + ' (' + labels[di] + '): ' + pt.val + '</title></circle>';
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

  function renderMarkdownSegment(text, idScope) {
    if (!text) return "";
    var codeBlockSeq = 0;

    function highlightCode(lang, raw) {
      var l = (lang || "").toLowerCase();
      var kwMap = {
        "true": 1, "false": 1, "null": 1, "nil": 1, "None": 1, "True": 1, "False": 1,
        "const": 1, "let": 1, "var": 1, "function": 1, "return": 1, "if": 1, "else": 1,
        "for": 1, "while": 1, "switch": 1, "case": 1, "break": 1, "continue": 1,
        "import": 1, "from": 1, "export": 1, "default": 1, "class": 1, "struct": 1,
        "type": 1, "func": 1, "package": 1, "defer": 1, "go": 1, "select": 1,
        "def": 1, "async": 1, "await": 1, "try": 1, "except": 1, "finally": 1,
        "SELECT": 1, "FROM": 1, "WHERE": 1, "INSERT": 1, "UPDATE": 1, "DELETE": 1,
        "JOIN": 1, "ORDER": 1, "GROUP": 1, "BY": 1, "LIMIT": 1, "CREATE": 1, "TABLE": 1
      };
      var tokenRe = /(https?:\/\/[^\s"'<>]+)|(\/\*[\s\S]*?\*\/|\/\/[^\n]*|#[^\n]*)|("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`)|(\b\d+(?:\.\d+)?\b)|(\b[A-Za-z_][A-Za-z0-9_]*\b)/g;
      var res = "";
      var last = 0;
      var m;
      while ((m = tokenRe.exec(raw)) !== null) {
        if (m.index > last) {
          res += escapeHTML(raw.slice(last, m.index));
        }
        if (m[1]) {
          res += escapeHTML(m[1]);
        } else if (m[2]) {
          if (l === "json") {
            res += escapeHTML(m[2]);
          } else {
            res += '<span class="tok-cmt">' + escapeHTML(m[2]) + "</span>";
          }
        } else if (m[3]) {
          var after = raw.slice(tokenRe.lastIndex);
          if ((l === "json" || l === "yaml" || l === "yml") && /^[ \t]*:/.test(after)) {
            res += '<span class="tok-key">' + escapeHTML(m[3]) + "</span>";
          } else {
            res += '<span class="tok-str">' + escapeHTML(m[3]) + "</span>";
          }
        } else if (m[4]) {
          res += '<span class="tok-num">' + escapeHTML(m[4]) + "</span>";
        } else if (m[5]) {
          if (kwMap[m[5]]) {
            res += '<span class="tok-kw">' + escapeHTML(m[5]) + "</span>";
          } else {
            res += escapeHTML(m[5]);
          }
        }
        last = tokenRe.lastIndex;
      }
      if (last < raw.length) {
        res += escapeHTML(raw.slice(last));
      }
      return res;
    }

    function inlineFormat(s) {
      if (!s) return "";
      var codeSlots = [];
      s = s.replace(/`([^`\n]+)`/g, function (_, inner) {
        var idx = codeSlots.length;
        codeSlots.push("<code>" + inner + "</code>");
        return "\x00ICODE" + idx + "\x00";
      });
      s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, function (_, label, url) {
        var idx = codeSlots.length;
        codeSlots.push('<a href="' + escapeAttr(url) + '" target="_blank" rel="noopener noreferrer">' + label + "</a>");
        return "\x00ICODE" + idx + "\x00";
      });
      s = s.replace(/\*\*\*([^*\n]+)\*\*\*/g, "<strong><em>$1</em></strong>");
      s = s.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
      s = s.replace(/(^|[^*])\*([^*\n]+)\*(?!\*)/g, "$1<em>$2</em>");
      s = s.replace(/~~([^~\n]+)~~/g, "<del>$1</del>");
      s = s.replace(/(^|[\s(>])(https?:\/\/[^\s<)]+)/g, function (all, pre, url) {
        var cleanUrl = url.replace(/[.,;:!?]+$/, "");
        var trail = url.slice(cleanUrl.length);
        return pre + '<a href="' + escapeAttr(cleanUrl) + '" target="_blank" rel="noopener noreferrer">' + cleanUrl + "</a>" + trail;
      });
      s = s.replace(/\x00ICODE(\d+)\x00/g, function (_, idx) {
        return codeSlots[Number(idx)] || "";
      });
      return s;
    }

    var parts = text.split(/```/);
    var out = "";
    var copyLabel = isRU() ? "Копировать" : "Copy";
    var copyTitle = isRU() ? "Копировать код" : "Copy code";
    for (var i = 0; i < parts.length; i++) {
      if (i % 2 === 1) {
        var langMatch = parts[i].match(/^([a-zA-Z0-9_+.-]*)\r?\n/);
        var lang = (langMatch ? langMatch[1] : "").toLowerCase();
        var block = langMatch ? parts[i].slice(langMatch[0].length) : parts[i];
        var adaptiveHtml = tryRenderAdaptiveComponent(lang, block.trim(), idScope, codeBlockSeq);
        codeBlockSeq++;
        if (adaptiveHtml) {
          out += adaptiveHtml;
          continue;
        }
        var cid = (idScope ? "code_" + idScope + "_" : "code_") + codeBlockSeq;
        var langDisplay = lang || "text";
        out += '<div class="code-wrap"><div class="code-header"><span class="code-lang">' + escapeHTML(langDisplay) + '</span>' +
          '<button type="button" class="copy-btn" data-copy-target="' + cid + '" title="' + copyTitle + '" aria-label="' + copyTitle + '">' +
          ICON_COPY + '<span>' + copyLabel + "</span></button></div>" +
          '<pre><code id="' + cid + '">' + highlightCode(lang, block) + "</code></pre></div>";
      } else {
        var seg = escapeHTML(parts[i]);
        var blockSlots = [];
        function putBlock(html) {
          var idx = blockSlots.length;
          blockSlots.push(html);
          return "\n\x00BLK" + idx + "\x00\n";
        }

        // Extract Markdown tables (with or without outer pipes)
        seg = seg.replace(/(?:^|\n)((?:[ \t]*\|?[^\n|]+\|.+[ \t]*\n)[ \t]*\|?[ \t:|-]+(?:\|[ \t:|-]+)+[ \t]*(?:\n[ \t]*\|?[^\n|]+\|.+[ \t]*)*)/g, function (fullMatch, tbl) {
          var rows = tbl.trim().split("\n");
          if (rows.length < 2) return fullMatch;
          function parseCells(line) {
            return line.replace(/^[ \t]*\||[\|][ \t]*$/g, "").split("|").map(function (c) { return c.trim(); });
          }
          var sepCells = parseCells(rows[1]);
          var isSep = sepCells.length > 0 && sepCells.every(function (c) { return /^[:\s|-]+$/.test(c) && c.indexOf("-") >= 0; });
          if (!isSep) return fullMatch;
          var aligns = sepCells.map(function (c) {
            var t = c.replace(/\s+/g, "");
            if (t.charAt(0) === ":" && t.charAt(t.length - 1) === ":") return "center";
            if (t.charAt(t.length - 1) === ":") return "right";
            return "";
          });
          var hdr = parseCells(rows[0]);
          var html = '<div class="md-table-wrap"><table class="md-table"><thead><tr>';
          hdr.forEach(function (h, hi) {
            var al = aligns[hi] ? ' style="text-align:' + aligns[hi] + '"' : "";
            html += "<th" + al + ">" + inlineFormat(h) + "</th>";
          });
          html += "</tr></thead><tbody>";
          for (var r = 2; r < rows.length; r++) {
            var cells = parseCells(rows[r]);
            html += "<tr>";
            cells.forEach(function (c, ci) {
              var al = aligns[ci] ? ' style="text-align:' + aligns[ci] + '"' : "";
              html += "<td" + al + ">" + inlineFormat(c) + "</td>";
            });
            html += "</tr>";
          }
          html += "</tbody></table></div>";
          return putBlock(html);
        });

        // Extract unfenced adaptive blocks (e.g. metrics {"items":...} or callout {"title":...})
        seg = seg.replace(/(?:^|\n)[ \t]*(metrics|status|status_list|callout|progress|checklist|breakdown|chart|bar_chart|line_chart|diagram|sequence)\s+([{\[][\s\S]*?[}\]])(?=[ \t]*(?:\n|$))/g, function (match, kind, escapedJson) {
          var unescaped = escapedJson.replace(/&quot;/g, '"').replace(/&amp;/g, "&").replace(/&lt;/g, "<").replace(/&gt;/g, ">");
          var rendered = tryRenderAdaptiveComponent(kind, unescaped.trim(), idScope, void 0);
          return rendered ? putBlock(rendered) : match;
        });

        // Extract pseudo-XML callouts (<callout type="...">...</callout>)
        seg = seg.replace(/&lt;callout(?:\s+type=&quot;([a-zA-Z0-9_-]+)&quot;)?&gt;([\s\S]*?)&lt;\/callout&gt;/gi, function (_, tag, body) {
          var lvl = (tag || "info").toLowerCase();
          if (lvl === "warn") lvl = "warning";
          var icon = (lvl === "warning") ? "⚠️" : ((lvl === "error" || lvl === "danger") ? "🛑" : ((lvl === "success") ? "✓" : "ℹ️"));
          return putBlock('<div class="adaptive-callout adaptive-callout-' + lvl + '"><div class="adaptive-callout-title">' + icon + " [" + lvl.toUpperCase() + ']</div><div class="adaptive-callout-body">' + inlineFormat((body || "").trim()) + "</div></div>");
        });

        // Extract pseudo-XML status (<status state="...">...</status>)
        seg = seg.replace(/&lt;status(?:\s+state=&quot;([a-zA-Z0-9_-]+)&quot;)?&gt;([\s\S]*?)&lt;\/status&gt;/gi, function (_, state, body) {
          var st = (state || "running").toLowerCase();
          var dotClass = (st === "running" || st === "ok" || st === "active" || st === "success") ? "status-ok" : ((st === "warning" || st === "degraded") ? "status-warn" : "status-err");
          return putBlock('<div class="adaptive-status-grid"><div class="adaptive-status-item"><span class="adaptive-status-dot ' + dotClass + '"></span><span class="adaptive-status-name">' + inlineFormat((body || "").trim()) + '</span><span class="adaptive-status-badge">' + st + "</span></div></div>");
        });

        // Extract pseudo-XML checklist (<checklist>...</checklist>)
        seg = seg.replace(/&lt;checklist&gt;([\s\S]*?)&lt;\/checklist&gt;/gi, function (_, body) {
          var lines = (body || "").trim().split("\n");
          var cHtml = '<div class="adaptive-checklist">';
          lines.forEach(function (ln) {
            var trimmed = ln.trim();
            if (!trimmed) return;
            var isDone = trimmed.indexOf("✓") === 0 || trimmed.indexOf("[x]") === 0;
            var textItem = trimmed.replace(/^[○•\-\*✓]\s*|^\[[ xX]\]\s*/, "");
            cHtml += '<div class="adaptive-check-item ' + (isDone ? "is-done" : "") + '"><span class="adaptive-check-box">' + (isDone ? "✓" : "○") + '</span><span class="adaptive-check-text">' + inlineFormat(textItem) + "</span></div>";
          });
          cHtml += "</div>";
          return putBlock(cHtml);
        });

        // Block-level line parser for paragraphs, headings, lists, blockquotes, and callouts
        var srcLines = seg.split(/\r?\n/);
        var segOut = "";
        var paraBuf = [];
        var listType = "";
        var listItems = [];

        function flushPara() {
          if (!paraBuf.length) return;
          segOut += "<p>" + paraBuf.map(inlineFormat).join("<br>") + "</p>";
          paraBuf = [];
        }
        function flushList() {
          if (!listItems.length) return;
          var tag = listType === "ol" ? "ol" : "ul";
          segOut += "<" + tag + ">" + listItems.map(function (it) { return "<li>" + inlineFormat(it) + "</li>"; }).join("") + "</" + tag + ">";
          listType = "";
          listItems = [];
        }

        for (var li = 0; li < srcLines.length; li++) {
          var line = srcLines[li];
          var trimmedLine = line.trim();

          if (!trimmedLine) {
            flushPara();
            continue;
          }

          var blkMatch = trimmedLine.match(/^\x00BLK(\d+)\x00$/);
          if (blkMatch) {
            flushPara();
            flushList();
            segOut += blockSlots[Number(blkMatch[1])] || "";
            continue;
          }

          if (/^(?:-{3,}|\*{3,}|_{3,})$/.test(trimmedLine)) {
            flushPara();
            flushList();
            segOut += '<hr class="md-hr">';
            continue;
          }

          var hMatch = line.match(/^(#{1,4})\s+(.+)$/);
          if (hMatch) {
            flushPara();
            flushList();
            var hLvl = hMatch[1].length;
            var hTag = hLvl === 1 ? "h2" : (hLvl === 2 ? "h3" : (hLvl === 3 ? "h4" : "h5"));
            segOut += "<" + hTag + ">" + inlineFormat(hMatch[2]) + "</" + hTag + ">";
            continue;
          }

          // GitHub callout (> [!NOTE|TIP|IMPORTANT|WARNING|CAUTION]) + consecutive > lines
          var coMatch = line.match(/^&gt;\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$/);
          if (coMatch) {
            flushPara();
            flushList();
            var coTag = coMatch[1];
            var coLvl = "info";
            var coIcon = "ℹ️";
            if (coTag === "WARNING" || coTag === "CAUTION") { coLvl = "warning"; coIcon = "⚠️"; }
            if (coTag === "TIP" || coTag === "IMPORTANT") { coLvl = "success"; coIcon = "💡"; }
            var coLines = [];
            if (coMatch[2]) coLines.push(coMatch[2]);
            while (li + 1 < srcLines.length && /^&gt;/.test(srcLines[li + 1])) {
              li++;
              coLines.push(srcLines[li].replace(/^&gt;\s?/, ""));
            }
            segOut += '<div class="adaptive-callout adaptive-callout-' + coLvl + '"><div class="adaptive-callout-title">' + coIcon + " " + coTag + '</div><div class="adaptive-callout-body">' + coLines.map(inlineFormat).join("<br>") + "</div></div>";
            continue;
          }

          if (/^&gt;/.test(line)) {
            flushPara();
            flushList();
            var bqLines = [line.replace(/^&gt;\s?/, "")];
            while (li + 1 < srcLines.length && /^&gt;/.test(srcLines[li + 1])) {
              li++;
              bqLines.push(srcLines[li].replace(/^&gt;\s?/, ""));
            }
            segOut += "<blockquote><p>" + bqLines.map(inlineFormat).join("<br>") + "</p></blockquote>";
            continue;
          }

          var taskMatch = line.match(/^[ \t]*[-*]\s+\[([ xX])\]\s+(.+)$/);
          if (taskMatch) {
            flushPara();
            flushList();
            var tDone = taskMatch[1] === "x" || taskMatch[1] === "X";
            segOut += '<div class="adaptive-check-item ' + (tDone ? "is-done" : "") + '"><span class="adaptive-check-box">' + (tDone ? "✓" : "○") + '</span><span class="adaptive-check-text">' + inlineFormat(taskMatch[2]) + "</span></div>";
            continue;
          }

          var ulMatch = line.match(/^[ \t]*[-*•]\s+(.+)$/);
          if (ulMatch) {
            flushPara();
            if (listType && listType !== "ul") flushList();
            listType = "ul";
            listItems.push(ulMatch[1]);
            continue;
          }

          var olMatch = line.match(/^[ \t]*\d+\.\s+(.+)$/);
          if (olMatch) {
            flushPara();
            if (listType && listType !== "ol") flushList();
            listType = "ol";
            listItems.push(olMatch[1]);
            continue;
          }

          flushList();
          paraBuf.push(line);
        }
        flushPara();
        flushList();
        out += segOut;
      }
    }
    return out;
  }

  function splitInlineThink(raw) {
    var s = String(raw || "");
    var thinkParts = [];
    var out = "";
    var insideThink = false;
    var tags = [
      { open: "<think>", close: "</think>" },
      { open: "<thought>", close: "</thought>" },
      { open: "<reasoning>", close: "</reasoning>" }
    ];
    while (s.length > 0) {
      var bestIdx = -1;
      var bestTag = null;
      for (var i = 0; i < tags.length; i++) {
        var idx = s.indexOf(tags[i].open);
        if (idx !== -1 && (bestIdx === -1 || idx < bestIdx)) {
          bestIdx = idx;
          bestTag = tags[i];
        }
      }
      if (bestIdx === -1) {
        var lt = s.lastIndexOf("<");
        if (lt !== -1) {
          var tail = s.slice(lt);
          var mayBeOpen = tags.some(function (tg) { return tg.open.indexOf(tail) === 0; });
          if (mayBeOpen) {
            out += s.slice(0, lt);
            insideThink = true;
            break;
          }
        }
        out += s;
        break;
      }
      if (bestIdx > 0) out += s.slice(0, bestIdx);
      var afterOpen = s.slice(bestIdx + bestTag.open.length);
      var closeIdx = afterOpen.indexOf(bestTag.close);
      if (closeIdx === -1) {
        var tBody = afterOpen.trim();
        if (tBody) thinkParts.push(tBody);
        insideThink = true;
        break;
      }
      var closedBody = afterOpen.slice(0, closeIdx).trim();
      if (closedBody) thinkParts.push(closedBody);
      s = afterOpen.slice(closeIdx + bestTag.close.length).replace(/^\n+/, "");
    }
    return { answer: out, thinking: thinkParts.join("\n\n"), insideThink: insideThink };
  }

  function renderSafeMarkdown(text, idScope) {
    if (!text) return "";
    var out = "";
    var rest = text;
    while (rest.length > 0) {
      var sIdx = rest.indexOf("<think>");
      if (sIdx === -1) {
        out += renderMarkdownSegment(rest, idScope);
        break;
      }
      if (sIdx > 0) {
        out += renderMarkdownSegment(rest.slice(0, sIdx), idScope);
      }
      var afterOpen = rest.slice(sIdx + 7);
      var eIdx = afterOpen.indexOf("</think>");
      if (eIdx === -1) {
        out += '<details class="thinking-block"><summary>Мысли...</summary><div class="thinking-content">' + escapeHTML(afterOpen.trim()) + "</div></details>";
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

  function foldHistoryThoughtsIntoPill(msgEl, bodyEl, prevActivityEl) {
    if (!msgEl || !bodyEl) return;
    var thinkBlocks = Array.from(bodyEl.querySelectorAll(".thinking-block"));
    if (thinkBlocks.length === 0) return;
    var ru = isRU();
    if (prevActivityEl && prevActivityEl.classList.contains("agent-activity")) {
      var actList = prevActivityEl.querySelector(".activity-list") || prevActivityEl;
      prevActivityEl.open = false;
      thinkBlocks.forEach(function (tb) { tb.open = false; actList.appendChild(tb); });
      var sumEl = prevActivityEl.querySelector(".activity-summary");
      if (sumEl && sumEl.textContent.indexOf(ru ? "мысл" : "thought") === -1) {
        sumEl.textContent = sumEl.textContent + (ru ? " · мысли" : " · thoughts");
      }
      return;
    }
    var pill = document.createElement("details");
    pill.className = "turn-status-pill is-done";
    pill.open = false;
    pill.innerHTML =
      '<summary class="turn-status-summary">' +
        '<span class="turn-status-dot" aria-hidden="true"></span>' +
        '<span class="turn-status-text"></span>' +
        '<span class="turn-status-meta muted"></span>' +
      '</summary>' +
      '<div class="turn-status-body"></div>';
    pill.querySelector(".turn-status-text").textContent = ru ? "Мысли модели" : "Model thoughts";
    var bodyWrap = pill.querySelector(".turn-status-body");
    thinkBlocks.forEach(function (tb) {
      // History thoughts stay collapsed inside the pill by default.
      tb.open = false;
      bodyWrap.appendChild(tb);
    });
    pill.open = false;
    if (bodyEl.parentNode === msgEl) {
      msgEl.insertBefore(pill, bodyEl);
    } else {
      msgEl.appendChild(pill);
    }
  }

  function normalizeUserMessageActions(scopeRoot) {
    // Safety net for server-rendered history (and any stale cached DOM):
    // own-message actions must live strictly BELOW the bubble inside
    // .msg-wrap, never inside .msg-user. Moves a trailing .msg-actions
    // out of the bubble and wraps the pair if needed.
    var root = scopeRoot || document;
    root.querySelectorAll(".msg-user .msg-actions").forEach(function (bar) {
      var bubble = bar.closest ? bar.closest(".msg-user") : null;
      if (!bubble) return;
      if (bubble.parentNode && bubble.parentNode.classList && bubble.parentNode.classList.contains("msg-wrap")) {
        bubble.parentNode.appendChild(bar);
        return;
      }
      var wrap = document.createElement("div");
      wrap.className = "msg-wrap";
      if (bubble.parentNode) bubble.parentNode.insertBefore(wrap, bubble);
      wrap.appendChild(bubble);
      wrap.appendChild(bar);
    });
  }

  var USER_MSG_COLLAPSE_LINES = 9;
  var USER_MSG_COLLAPSE_CHARS = 700;
  var expandedUserMsgIDs = new Set();
  function userMsgCollapseKey(msgEl) {
    return msgEl.getAttribute("data-msg-id") || msgEl.getAttribute("data-created-at") || "";
  }
  function syncMsgExpandBtn(msgEl, btn, collapsed) {
    btn.textContent = collapsed ? (isRU() ? "Показать полностью" : "Show more") : (isRU() ? "Свернуть" : "Show less");
    btn.setAttribute("aria-expanded", collapsed ? "false" : "true");
  }
  function setMsgExpandState(msgEl, expanded) {
    msgEl.classList.toggle("msg-collapsed", !expanded);
    msgEl.classList.toggle("msg-expanded", expanded);
    var btn = msgEl.querySelector(":scope > .msg-expand-btn");
    if (btn) syncMsgExpandBtn(msgEl, btn, !expanded);
  }
  function applyUserMessageCollapse(msgEl) {
    if (!msgEl || !msgEl.classList || !msgEl.classList.contains("msg-user")) return;
    var body = msgEl.querySelector(".msg-body");
    if (!body) return;
    var key = userMsgCollapseKey(msgEl);
    var existingBtn = msgEl.querySelector(":scope > .msg-expand-btn");
    if (existingBtn) {
      setMsgExpandState(msgEl, key !== "" && expandedUserMsgIDs.has(key));
      return;
    }
    var text = (body.textContent || "");
    var lines = text.split("\n").length;
    var chars = text.length;
    if (lines <= USER_MSG_COLLAPSE_LINES && chars <= USER_MSG_COLLAPSE_CHARS) {
      // Re-measure once layout settles: the rAF-time geometry can be wrong
      // before fonts load, which previously collapsed short bubbles or
      // missed the collapse entirely.
      requestAnimationFrame(function () {
        if (!msgEl.isConnected || msgEl.querySelector(":scope > .msg-expand-btn")) return;
        var bodyNow = msgEl.querySelector(".msg-body");
        if (!bodyNow) return;
        var textNow = bodyNow.textContent || "";
        if (textNow.split("\n").length <= USER_MSG_COLLAPSE_LINES && textNow.length <= USER_MSG_COLLAPSE_CHARS) return;
        var lineHeightNow = parseFloat(getComputedStyle(bodyNow).lineHeight) || 24;
        var approxNow = lineHeightNow > 0 ? Math.ceil((bodyNow.scrollHeight || 0) / lineHeightNow) : 0;
        if (approxNow <= USER_MSG_COLLAPSE_LINES && textNow.length <= USER_MSG_COLLAPSE_CHARS) return;
        applyUserMessageCollapse(msgEl);
      });
      return;
    }
    // Measure rendered height at current width (wrapping drives line count).
    var bodyHeight = body.scrollHeight || 0;
    var lineHeight = parseFloat(getComputedStyle(body).lineHeight) || 24;
    var approxLines = lineHeight > 0 ? Math.ceil(bodyHeight / lineHeight) : lines;
    if (approxLines <= USER_MSG_COLLAPSE_LINES && chars <= USER_MSG_COLLAPSE_CHARS) return;
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "msg-expand-btn";
    msgEl.appendChild(btn);
    setMsgExpandState(msgEl, key !== "" && expandedUserMsgIDs.has(key));
  }
  function applyAllUserMessageCollapses(scopeRoot) {
    var root = scopeRoot || document;
    root.querySelectorAll(".msg-user").forEach(function (el) { applyUserMessageCollapse(el); });
  }

  function groupHistoryTools(scopeRoot) {
    var root = scopeRoot || document;
    normalizeUserMessageActions(root);
    applyAllUserMessageCollapses(root);
    root.querySelectorAll(".msg-body[data-md='1']").forEach(function (el) {
      if (el.dataset.mdReady === "1") return;
      var msgEl = el.closest ? el.closest(".msg") : null;
      var msgScope = (msgEl && (msgEl.getAttribute("data-msg-id") || msgEl.getAttribute("data-scope-id"))) || el.getAttribute("data-scope-id") || "";
      el.innerHTML = renderSafeMarkdown(el.textContent || "", msgScope || void 0);
      el.dataset.mdReady = "1";
    });

    var list = root.querySelector ? (root.id === "akes-messages" ? root : root.querySelector("#akes-messages")) : document.getElementById("akes-messages");
    if (!list) return;
    var nodes = Array.from(list.children);
    var run = [];
    var firstTarget = null;
    var lastActivityEl = null;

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
          var execMeta = null;
          if (toolName === "code_execute" && preview.indexOf("{") === 0) {
            try {
              execMeta = JSON.parse(preview);
            } catch (_) {
              execMeta = null;
            }
          }
          var isExecErr = !!(execMeta && ((execMeta.status && execMeta.status !== "completed") || (Number.isFinite(execMeta.exit_code) && execMeta.exit_code !== 0)));
          var isErr = preview.indexOf("ERROR") === 0 || el.classList.contains("tool-error") || isExecErr;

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
          if (execMeta) {
            var langLabel = execMeta.language ? "[" + execMeta.language + "] " : "";
            var stLabel = execMeta.status || (isErr ? "failed" : "completed");
            var exitLabel = Number.isFinite(execMeta.exit_code) ? " · exit=" + execMeta.exit_code : "";
            var durLabel = Number.isFinite(execMeta.duration_ms) ? " · " + execMeta.duration_ms + " ms" : "";
            var errHint = execMeta.error ? " — " + execMeta.error : (isErr && execMeta.stderr ? " — " + String(execMeta.stderr).split("\n")[0] : "");
            var artHint = Array.isArray(execMeta.generated_artifacts) && execMeta.generated_artifacts.length > 0
              ? " · " + execMeta.generated_artifacts.length + (isRU() ? " артеф." : " artifact(s)")
              : "";
            desc.textContent = langLabel + stLabel + exitLabel + durLabel + artHint + errHint;
          } else {
            desc.textContent = preview.length > 90 ? preview.slice(0, 90) + "…" : preview;
          }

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
        lastActivityEl = det;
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
        if (el.classList.contains("msg-assistant")) {
          var ab = el.querySelector(".msg-body");
          if (ab) foldHistoryThoughtsIntoPill(el, ab, lastActivityEl);
          lastActivityEl = null;
        } else if (!el.classList.contains("agent-activity")) {
          lastActivityEl = null;
        }
      }
    });
    flushRun();
  }

  function showToast(msg, durationMs) {
    uiToast(msg, "info", durationMs || 1800);
  }

  function copyText(text, btn) {
    function markDone() {
      if (btn) {
        btn.classList.add("is-copied");
        var prevHTML = btn.innerHTML;
        if (btn.classList.contains("copy-btn")) {
          btn.innerHTML = ICON_CHECK + "<span>" + (isRU() ? "Скопировано" : "Copied") + "</span>";
        } else {
          btn.innerHTML = ICON_CHECK;
        }
        setTimeout(function () {
          btn.classList.remove("is-copied");
          btn.innerHTML = prevHTML;
        }, 1300);
      }
      showToast(isRU() ? "Скопировано в буфер обмена" : "Copied to clipboard");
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
            var hLink = document.querySelector('.history-item[href*="conv=' + encodeURIComponent(cid) + '"]');
            if (hLink) {
              var hasPin = !!hLink.querySelector(".history-pin-ico");
              hLink.replaceChildren();
              if (hasPin) {
                var pSpan = document.createElement("span");
                pSpan.className = "history-pin-ico";
                pSpan.title = "Закреплено";
                pSpan.textContent = "📌";
                hLink.appendChild(pSpan);
                hLink.appendChild(document.createTextNode(" " + nextTitle.trim()));
              } else {
                hLink.textContent = nextTitle.trim();
              }
              hLink.title = nextTitle.trim();
              renameBtn.setAttribute("data-conv-title", nextTitle.trim());
            }
            var chatTitleEl = document.querySelector(".chat-title");
            var chatFormEl = document.getElementById("akes-chat-form");
            if (chatTitleEl && chatFormEl && chatFormEl.getAttribute("data-conv-id") === cid) {
              chatTitleEl.textContent = nextTitle.trim();
            }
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

  // Settings section tabs with URL hash persistence (single-row subnav on /settings)
  function initSettingsTabs() {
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
      var activeLabel = "";
      tabs.forEach(function (t) {
        var active = t.getAttribute("data-settings-tab") === name;
        t.classList.toggle("active", active);
        t.setAttribute("aria-selected", active ? "true" : "false");
        if (active) {
          t.setAttribute("aria-current", "page");
          activeLabel = (t.textContent || "").replace(/\s+/g, " ").trim();
        } else {
          t.removeAttribute("aria-current");
        }
      });
      var hdrTitle = document.querySelector(".workspace-header .hdr-title");
      if (hdrTitle && activeLabel) hdrTitle.textContent = activeLabel;
    }
    function applyFromHash() {
      var initial = (window.location.hash || "").replace(/^#/, "");
      if (initial === "capabilities" || initial === "providers") initial = "models";
      if (initial === "budget" || initial === "privacy" || initial === "rules") initial = "assistant";
      if (initial === "appearance") initial = "interface";
      if (initial === "version") initial = "updates";
      if (initial === "system") {
        window.location.replace("/admin#system");
        return;
      }
      if (initial && document.querySelector('[data-settings-panel="' + initial + '"]')) {
        activate(initial);
      } else {
        activate("models");
      }
    }
    applyFromHash();
    window.addEventListener("hashchange", applyFromHash);
    registerCleanup(function () { window.removeEventListener("hashchange", applyFromHash); });
    tabs.forEach(function (t) {
      if (t.dataset.tabBound) return;
      t.dataset.tabBound = "1";
      t.addEventListener("click", function (e) {
        e.preventDefault();
        var name = t.getAttribute("data-settings-tab");
        activate(name);
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, "", "#" + name);
        }
      });
    });
  }

  // Provider presets, model browser triggers, and personal AGENTS.md starter helper
  // (lives in app.js so PJAX navigation always keeps these handlers working)
  function akesUpdateLocalHint(form) {
    if (!form) return;
    var kind = form.kind ? form.kind.value : "";
    var isLocal = kind === "local";
    if (form.allow_private_network) form.allow_private_network.checked = isLocal;
    var hint = document.getElementById("akes-local-allowlist-hint") || document.getElementById("wiz-local-hint");
    if (hint) hint.hidden = !isLocal;
  }
  window.akesUpdateLocalHint = akesUpdateLocalHint;

  function akesApplyPreset(sel) {
    if (!sel || !sel.options) return;
    var opt = sel.options[sel.selectedIndex];
    if (!opt) return;
    var form = sel.form;
    var kind = opt.getAttribute("data-kind") || "cloud_api";
    var url = opt.getAttribute("data-url") || "";
    var model = opt.getAttribute("data-model") || "";
    var notes = opt.getAttribute("data-notes") || "";
    var kindEl = (form && form.kind) || document.getElementById("wiz-kind");
    if (kindEl) kindEl.value = kind;
    akesUpdateLocalHint(form);
    var wizHint = document.getElementById("wiz-local-hint");
    if (wizHint) wizHint.hidden = kind !== "local";
    var noteEl = document.getElementById("akes-preset-note") || document.getElementById("wiz-preset-note");
    if (noteEl) {
      noteEl.textContent = notes;
      noteEl.hidden = !notes;
    }
    var urlEl = (form && form.base_url) || document.getElementById("wiz-url");
    if (urlEl) {
      if (!urlEl.dataset.presetBound) {
        urlEl.dataset.presetBound = "1";
        urlEl.addEventListener("input", function () {
          var curOpt = sel.options[sel.selectedIndex];
          var presetUrl = curOpt ? (curOpt.getAttribute("data-url") || "") : "";
          sel.dataset.userEditedUrl = (!presetUrl && urlEl.value.trim()) ? "1" : "0";
        });
      }
      var prevPresetUrl = sel.dataset.lastPresetUrl || "";
      if (url) {
        if (sel.dataset.userEditedUrl !== "1" || !urlEl.value || urlEl.value === prevPresetUrl) {
          urlEl.value = url;
        }
        sel.dataset.userEditedUrl = "0";
      } else if (urlEl.value === prevPresetUrl) {
        urlEl.value = "";
        sel.dataset.userEditedUrl = "0";
      }
      sel.dataset.lastPresetUrl = url;
    }
    var modelEl = (form && form.model_id) || document.getElementById("wiz-model");
    if (model && modelEl && !modelEl.value) modelEl.value = model;
    var wizName = document.getElementById("wiz-name");
    if (wizName && opt.value) wizName.value = opt.text;
  }
  window.akesApplyPreset = akesApplyPreset;

  function akesLoadModels(id, current, csrf, name, baseURL, authMode) {
    var box = document.getElementById("akes-models-" + id);
    if (!box) return;
    if (!box.hidden && box.dataset.loaded === "1") {
      box.hidden = true;
      return;
    }
    box.dataset.loaded = "1";
    if (!window.akesRenderModelBrowser) {
      box.hidden = false;
      box.textContent = box.dataset.browserUnavail || "Model browser unavailable.";
      return;
    }
    window.akesRenderModelBrowser(box, {
      connId: id,
      currentModel: current,
      chatOnly: false,
      preferCached: false,
      onSelect: function (pickedModel) {
        var form = document.createElement("form");
        form.method = "post";
        form.action = "/providers/" + encodeURIComponent(id) + "/update";
        function addHidden(k, v) {
          var inp = document.createElement("input");
          inp.type = "hidden"; inp.name = k; inp.value = v || "";
          form.appendChild(inp);
        }
        addHidden("csrf_token", csrf);
        addHidden("name", name);
        addHidden("base_url", baseURL);
        addHidden("auth_mode", authMode);
        addHidden("model_id", pickedModel);
        addHidden("quick_model_switch", "1");
        if (window.akesSubmitForm) {
          window.akesSubmitForm(form, null);
        } else {
          document.body.appendChild(form);
          form.submit();
        }
      }
    });
  }
  window.akesLoadModels = akesLoadModels;

  function akesFillStarterRules() {
    var ta = document.getElementById("akes-user-rules-text");
    var ps = document.getElementById("akes-rules-preset");
    if (!ta) return;
    ta.value = [
      "# Personal Engineering & Chat Rules (Agent Starter Kit style)",
      "- Design & evidence first: verify file paths, symbol names, and command outputs before claiming results.",
      "- Root-cause discipline: investigate root causes instead of patching symptoms blindly.",
      "- Verification gate: never report tests or checks as passing unless run after the final edit with all cases verified.",
      "- Keep changes modular, avoid logic duplication, and preserve existing comments/contracts.",
      "- Be concise and structured; clearly separate observed facts from assumptions."
    ].join("\n");
    if (ps) ps.value = "agent-starter-kit";
    if (ta.form) {
      var cb = ta.form.querySelector('input[name="enabled"]');
      if (cb) cb.checked = true;
    }
  }
  window.akesFillStarterRules = akesFillStarterRules;

  function akesPickRoleModel() {
    var box = document.getElementById("akes-role-model-browser");
    var input = document.getElementById("akes-role-model-input");
    if (!box || !input) return;
    var form = input.form;
    var connId = form && form.connection_id ? form.connection_id.value : "";
    if (!connId) {
      box.hidden = false;
      box.textContent = box.dataset.pickConnMsg || "Select a connection above first.";
      return;
    }
    if (!box.hidden && box.dataset.connId === connId) {
      box.hidden = true;
      return;
    }
    box.dataset.connId = connId;
    if (window.akesRenderModelBrowser) {
      window.akesRenderModelBrowser(box, {
        connId: connId,
        currentModel: input.value.trim(),
        chatOnly: false,
        preferCached: true,
        onSelect: function (picked) {
          input.value = picked;
          box.hidden = true;
        }
      });
    }
  }
  window.akesPickRoleModel = akesPickRoleModel;

  function initProviderSettingsHelpers() {
    var newForm = document.querySelector("#akes-new-provider form");
    var sel = newForm ? newForm.querySelector("select[name=provider_preset]") : null;
    if (sel && newForm.base_url && !newForm.base_url.value) {
      akesApplyPreset(sel);
    }
  }

  // Projects server-side Folder Explorer modal
  function initProjectDirBrowser() {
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
              navBtn.innerHTML = '<span class="dir-row-icon" aria-hidden="true"></span><span class="dir-row-name"></span>' + (ent.is_git ? '<span class="badge badge-ok">git</span>' : '');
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
    function onDirKeyDown(evt) {
      if (evt.key === "Escape" && !modal.hidden) closeModal();
    }
    document.addEventListener("keydown", onDirKeyDown);
    registerCleanup(function () {
      document.removeEventListener("keydown", onDirKeyDown);
    });
  }

  // Chat streaming, attachments, and voice recording
  function initChatSection() {
  var chatForm = document.getElementById("akes-chat-form");
  if (!chatForm) return;

  var convId = chatForm.getAttribute("data-conv-id") || "";
  var msgInput = document.getElementById("akes-chat-input");
  var msgList = document.getElementById("akes-messages");
  var chatScroller = msgList || document.querySelector(".main-area:has(.chat-main)");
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
  var queuedTurnText = "";
  var queuedTurnBubble = null;
  var lastTurnFinishedAt = 0;
  var lastAudioBlob = null;
  var lastAudioName = "voice.webm";

  var scrollJumpBtn = document.getElementById("akes-scroll-bottom-btn");
  var userScrolledUp = false;
  var programmaticScroll = false;
  var lastScrollTop = chatScroller ? chatScroller.scrollTop : 0;
  var touchStartY = 0;
  var pinScrollRaf = 0;
  function isMsgListNearBottom(threshold) {
    if (!chatScroller) return true;
    return (chatScroller.scrollHeight - chatScroller.scrollTop - chatScroller.clientHeight) < (threshold || 64);
  }
  function syncScrollBottomBtn() {
    if (!scrollJumpBtn || !chatScroller || !msgList) return;
    var hasOverflow = (chatScroller.scrollHeight - chatScroller.clientHeight) > 80;
    scrollJumpBtn.hidden = !(hasOverflow && userScrolledUp && !isMsgListNearBottom(90));
  }
  function scrollChatToBottom(smooth) {
    if (!chatScroller) return;
    programmaticScroll = true;
    if (smooth && chatScroller.scrollTo) {
      chatScroller.scrollTo({ top: chatScroller.scrollHeight, behavior: "smooth" });
    } else {
      chatScroller.scrollTop = chatScroller.scrollHeight;
      lastScrollTop = chatScroller.scrollTop;
    }
    requestAnimationFrame(function () {
      lastScrollTop = chatScroller.scrollTop;
      programmaticScroll = false;
      syncScrollBottomBtn();
    });
  }
  function scrollMsgListIfPinned() {
    if (!msgList || userScrolledUp) {
      syncScrollBottomBtn();
      return;
    }
    scrollChatToBottom(false);
  }
  function schedulePinnedScroll() {
    if (!msgList || userScrolledUp || pinScrollRaf) return;
    pinScrollRaf = requestAnimationFrame(function () {
      pinScrollRaf = 0;
      scrollMsgListIfPinned();
    });
  }
  function resetMsgListPin() {
    userScrolledUp = false;
    if (msgList) {
      scrollChatToBottom(false);
      schedulePinnedScroll();
    }
  }
  if (msgList) {
    scrollChatToBottom(false);
    if (chatScroller) {
      chatScroller.addEventListener("scroll", function () {
        var curTop = chatScroller.scrollTop;
        if (!programmaticScroll) {
          if (isMsgListNearBottom(64)) {
            userScrolledUp = false;
          } else if (curTop < lastScrollTop - 2) {
            userScrolledUp = true;
          }
          syncScrollBottomBtn();
        }
        lastScrollTop = curTop;
      }, { passive: true });
      chatScroller.addEventListener("wheel", function (evt) {
        if (evt.deltaY < -2) {
          userScrolledUp = true;
          syncScrollBottomBtn();
        }
      }, { passive: true });
      chatScroller.addEventListener("touchstart", function (evt) {
        if (evt.touches && evt.touches[0]) touchStartY = evt.touches[0].clientY;
      }, { passive: true });
      chatScroller.addEventListener("touchmove", function (evt) {
        if (evt.touches && evt.touches[0] && (evt.touches[0].clientY - touchStartY) > 10) {
          userScrolledUp = true;
          syncScrollBottomBtn();
        }
      }, { passive: true });
      if (typeof ResizeObserver === "function") {
        var chatResizeObs = new ResizeObserver(function () {
          schedulePinnedScroll();
        });
        chatResizeObs.observe(msgList);
        if (chatForm) chatResizeObs.observe(chatForm);
        registerCleanup(function () {
          chatResizeObs.disconnect();
          if (pinScrollRaf) {
            cancelAnimationFrame(pinScrollRaf);
            pinScrollRaf = 0;
          }
        });
      }
    }
    if (scrollJumpBtn) {
      scrollJumpBtn.addEventListener("click", function () {
        userScrolledUp = false;
        scrollChatToBottom(true);
      });
    }
  }

  // Quick jump rail: one tick per own (user) message on the right edge,
  // like Gemini's conversation navigator. Hover expands ticks and shows a
  // preview tooltip; click scrolls that message into view and flashes it.
  var jumpRail = null;
  var jumpRailRaf = 0;
  function userMsgRootEl(msgEl) {
    if (!msgEl) return null;
    if (msgEl.classList && msgEl.classList.contains("msg-wrap")) return msgEl;
    if (msgEl.parentNode && msgEl.parentNode.classList && msgEl.parentNode.classList.contains("msg-wrap")) {
      return msgEl.parentNode;
    }
    return msgEl;
  }
  function collectUserJumpTargets() {
    if (!msgList) return [];
    var roots = [];
    var seen = new Set();
    msgList.querySelectorAll(".msg-user").forEach(function (el) {
      var root = userMsgRootEl(el);
      if (!root || seen.has(root)) return;
      seen.add(root);
      var body = el.querySelector(".msg-body");
      var preview = body ? (body.textContent || "").replace(/\s+/g, " ").trim() : "";
      if (preview.length > 90) preview = preview.slice(0, 90) + "…";
      roots.push({ root: root, el: el, preview: preview, createdAt: el.getAttribute("data-created-at") || "" });
    });
    return roots;
  }
  function ensureJumpRail() {
    if (jumpRail && jumpRail.isConnected) return jumpRail;
    var host = (msgList && msgList.closest(".chat-main")) || document.querySelector(".chat-main") || document.body;
    // Offset by the real scrollbar width so ticks never sit on the
    // native scroll thumb (Windows classic scrollbar ~17px).
    if (chatScroller) {
      var gutter = Math.max(0, chatScroller.offsetWidth - chatScroller.clientWidth);
      host.style.setProperty("--jump-rail-offset", (gutter + 6) + "px");
    }
    jumpRail = document.createElement("nav");
    jumpRail.className = "msg-jump-rail";
    jumpRail.setAttribute("aria-label", isRU() ? "Мои сообщения" : "Jump to my messages");
    host.appendChild(jumpRail);
    return jumpRail;
  }
  function scheduleJumpRailSync() {
    if (jumpRailRaf) return;
    jumpRailRaf = requestAnimationFrame(function () {
      jumpRailRaf = 0;
      syncJumpRail();
    });
  }
  function activeJumpIndex(targets) {
    if (!chatScroller || !targets.length) return -1;
    var scrollerRect = chatScroller.getBoundingClientRect();
    var anchorY = scrollerRect.top + Math.min(160, scrollerRect.height * 0.25);
    var active = 0;
    for (var i = 0; i < targets.length; i++) {
      var r = targets[i].root.getBoundingClientRect();
      if (r.top <= anchorY) active = i;
      else break;
    }
    return active;
  }
  function syncJumpRail() {
    if (!msgList || !convId) return;
    var targets = collectUserJumpTargets();
    var rail = ensureJumpRail();
    if (!rail) return;
    if (targets.length < 2) {
      rail.hidden = true;
      rail.innerHTML = "";
      return;
    }
    rail.hidden = false;
    // Density by count so very long chats compress instead of
    // overflowing the viewport (max-height 78vh with overflow visible
    // otherwise clips ticks at the edges).
    if (targets.length > 42) rail.dataset.density = "dense";
    else if (targets.length > 22) rail.dataset.density = "many";
    else delete rail.dataset.density;
    var activeIdx = activeJumpIndex(targets);
    var needsRebuild = rail.childElementCount !== targets.length;
    if (!needsRebuild) {
      for (var i = 0; i < targets.length; i++) {
        var prev = rail.children[i] && rail.children[i].getAttribute("data-preview");
        if (prev !== targets[i].preview) { needsRebuild = true; break; }
      }
    }
    if (needsRebuild) {
      rail.innerHTML = "";
      targets.forEach(function (t, idx) {
        var btn = document.createElement("button");
        btn.type = "button";
        btn.className = "msg-jump-tick";
        btn.dataset.jumpIndex = String(idx);
        btn.setAttribute("data-preview", t.preview);
        btn.setAttribute("aria-label", t.preview || (isRU() ? "Моё сообщение" : "My message"));
        var bar = document.createElement("span");
        bar.className = "msg-jump-tick-bar";
        btn.appendChild(bar);
        var tip = document.createElement("span");
        tip.className = "msg-jump-tip";
        tip.textContent = t.preview;
        btn.appendChild(tip);
        btn.addEventListener("click", function () {
          jumpToUserMessage(idx);
        });
        rail.appendChild(btn);
      });
    }
    Array.prototype.forEach.call(rail.children, function (btn, idx) {
      btn.classList.toggle("is-active", idx === activeIdx);
    });
  }
  function jumpToUserMessage(idx) {
    var targets = collectUserJumpTargets();
    var t = targets[idx];
    if (!t || !chatScroller) return;
    var rootRect = t.root.getBoundingClientRect();
    var scrollerRect = chatScroller.getBoundingClientRect();
    var delta = rootRect.top - scrollerRect.top - 90;
    userScrolledUp = true;
    syncScrollBottomBtn();
    chatScroller.scrollBy({ top: delta, behavior: "smooth" });
    t.root.classList.remove("msg-jump-flash");
    void t.root.offsetWidth;
    t.root.classList.add("msg-jump-flash");
    window.setTimeout(function () { t.root.classList.remove("msg-jump-flash"); }, 1600);
  }
  if (msgList && convId) {
    if (chatScroller) {
      chatScroller.addEventListener("scroll", scheduleJumpRailSync, { passive: true });
    }
    var jumpObs = new MutationObserver(function () { scheduleJumpRailSync(); });
    jumpObs.observe(msgList, { childList: true, subtree: false });
    scheduleJumpRailSync();
    registerCleanup(function () {
      jumpObs.disconnect();
      if (jumpRailRaf) cancelAnimationFrame(jumpRailRaf);
      if (jumpRail && jumpRail.parentNode) jumpRail.remove();
      jumpRail = null;
    });
  }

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

  function formatAttachmentSize(bytes) {
    var size = Number(bytes) || 0;
    if (size < 1024) return size + " B";
    var units = ["KB", "MB", "GB", "TB"];
    var value = size;
    for (var i = 0; i < units.length; i++) {
      value /= 1024;
      if (value < 1024 || i === units.length - 1) return value.toFixed(1) + " " + units[i];
    }
    return "";
  }

  function syncAttachmentUI() {
    if (attHidden) {
      attHidden.value = pendingAttachments.map(function (a) { return a.id; }).join(",");
    }
    if (!attBadges) return;
    attBadges.innerHTML = "";
    pendingAttachments.forEach(function (att, idx) {
      var card = document.createElement("div");
      card.className = "attachment-card attachment-pending";
      if (att.kind === "image") {
        var img = document.createElement("img");
        img.src = "/attachments/" + encodeURIComponent(att.id);
        img.alt = att.safe_name || "image";
        img.className = "attachment-preview";
        card.appendChild(img);
      } else {
        var icon = document.createElement("span");
        icon.className = "attachment-file-icon";
        icon.setAttribute("aria-hidden", "true");
        icon.textContent = att.kind === "audio" ? "♫" : (att.kind === "video" ? "▶" : "▤");
        card.appendChild(icon);
      }
      var info = document.createElement("span");
      info.className = "attachment-info";
      var name = document.createElement("span");
      name.className = "attachment-name";
      name.textContent = att.safe_name || att.id;
      name.title = att.safe_name || att.id;
      info.appendChild(name);
      var meta = document.createElement("span");
      meta.className = "attachment-meta";
      meta.textContent = (att.mime_type || att.kind || "file") + " · " + formatAttachmentSize(att.size_bytes);
      info.appendChild(meta);
      card.appendChild(info);
      var del = document.createElement("button");
      del.type = "button";
      del.className = "att-chip-del attachment-remove";
      del.textContent = "×";
      del.title = isRU() ? "Убрать вложение" : "Remove attachment";
      del.setAttribute("aria-label", del.title);
      del.addEventListener("click", function () {
        pendingAttachments.splice(idx, 1);
        syncAttachmentUI();
      });
      card.appendChild(del);
      attBadges.appendChild(card);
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
      closeAllPopovers(null);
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

    function onImgDocClick(e) {
      var attImg = e.target.closest(".msg-att-img, .att-chip img");
      if (attImg) {
        e.preventDefault();
        openImageModal(attImg.getAttribute("src"));
        return;
      }
      if (e.target.closest("[data-modal-close]")) {
        closeImageModal();
      }
    }
    function onImgKeyDown(e) {
      if (e.key === "Escape" && !imgModal.hidden) closeImageModal();
    }
    document.addEventListener("click", onImgDocClick);
    document.addEventListener("keydown", onImgKeyDown);
    registerCleanup(function () {
      document.removeEventListener("click", onImgDocClick);
      document.removeEventListener("keydown", onImgKeyDown);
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

  function formatMsgTimestamp(value) {
    if (!value) return "";
    var d = value instanceof Date ? value : new Date(value);
    if (isNaN(d.getTime())) return "";
    var today = new Date();
    var sameDay = d.getFullYear() === today.getFullYear() && d.getMonth() === today.getMonth() && d.getDate() === today.getDate();
    var timePart = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    if (sameDay) return timePart;
    return d.toLocaleDateString([], { day: "2-digit", month: "2-digit" }) + ", " + timePart;
  }

  document.querySelectorAll(".msg-time[data-created-at]").forEach(function (el) {
    var label = formatMsgTimestamp(el.getAttribute("data-created-at"));
    if (label) el.textContent = label;
  });

  function createStreamErrorCard(title, detail) {
    var card = document.createElement("div");
    card.className = "stream-error-card";
    card.setAttribute("role", "alert");
    var head = document.createElement("div");
    head.className = "stream-error-card-head";
    var icon = document.createElement("span");
    icon.className = "stream-error-card-icon";
    icon.textContent = "⚠️";
    icon.setAttribute("aria-hidden", "true");
    var titleEl = document.createElement("strong");
    titleEl.className = "stream-error-card-title";
    titleEl.textContent = title || (isRU() ? "Ошибка ответа" : "Response error");
    head.appendChild(icon);
    head.appendChild(titleEl);
    card.appendChild(head);
    if (detail) {
      var detailEl = document.createElement("div");
      detailEl.className = "stream-error-card-detail";
      detailEl.textContent = detail;
      card.appendChild(detailEl);
    }
    return card;
  }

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
    var createdAt = msgEl.getAttribute("data-created-at") || "";
    if (createdAt) {
      var timeEl = document.createElement("span");
      timeEl.className = "msg-time mono tabular-nums";
      timeEl.textContent = formatMsgTimestamp(createdAt);
      if (timeEl.textContent) bar.appendChild(timeEl);
    }
    if (role === "user" && msgEl.parentNode && !msgEl.parentNode.classList.contains("msg-wrap")) {
      var wrapEl = document.createElement("div");
      wrapEl.className = "msg-wrap";
      msgEl.parentNode.insertBefore(wrapEl, msgEl);
      wrapEl.appendChild(msgEl);
    }
    if (role === "user" && msgEl.parentNode && msgEl.parentNode.classList.contains("msg-wrap")) {
      msgEl.parentNode.appendChild(bar);
    } else {
      msgEl.appendChild(bar);
    }
  }

  function createApprovalCard(act) {
    var aid = act.action_id || act.id;
    if (!aid) return null;
    if (document.querySelector('.approval-card[data-action-id="' + aid + '"]')) return null;
    var ru = isRU();
    var card = document.createElement("div");
    card.className = "card approval-card";
    card.setAttribute("data-action-id", aid);
    if (act.command === "file.scope") card.setAttribute("data-file-scope", "true");
    card.setAttribute("data-suggested-commands", JSON.stringify(act.suggested_commands || []));
    card.setAttribute("data-suggested-resource-roots", JSON.stringify(act.suggested_resource_roots || []));

    var header = document.createElement("div");
    header.className = "approval-header";
    var badge = document.createElement("span");
    badge.className = "badge";
    badge.style.fontWeight = "600";
    badge.style.color = "var(--warning)";
    badge.textContent = ru ? "Требуется подтверждение" : "Approval Required";
    var risk = document.createElement("span");
    risk.className = "muted";
    risk.style.fontSize = "0.8rem";
    risk.textContent = (ru ? "риск: " : "risk: ") + (act.risk || "medium");
    header.appendChild(badge);
    header.appendChild(risk);
    card.appendChild(header);

    var cmdWrap = document.createElement("div");
    cmdWrap.className = "approval-cmd";
    var pre = document.createElement("pre");
    var code = document.createElement("code");
    var fileScope = act.command === "file.scope";
    var fullCmd = fileScope ? (ru ? "Групповая область файловых операций" : "Grouped file-operation scope") : (act.command || "");
    if (!fileScope && Array.isArray(act.args) && act.args.length) fullCmd += " " + act.args.join(" ");
    code.textContent = fullCmd;
    pre.appendChild(code);
    cmdWrap.appendChild(pre);
    card.appendChild(cmdWrap);

    if (act.reason) {
      var rDiv = document.createElement("div");
      rDiv.className = "approval-reason";
      rDiv.style.fontSize = "0.85rem";
      rDiv.style.marginTop = "0.35rem";
      rDiv.innerHTML = "<strong>" + (ru ? "Причина:" : "Reason:") + "</strong> " + escapeHTML(act.reason);
      card.appendChild(rDiv);
    }
    if (act.scope_summary) {
      var sDiv = document.createElement("div");
      sDiv.className = "approval-scope";
      sDiv.style.fontSize = "0.82rem";
      sDiv.style.marginTop = "0.25rem";
      sDiv.innerHTML = "<strong>" + (ru ? "Область разрешения:" : "Permission scope:") + "</strong> " + escapeHTML(act.scope_summary);
      card.appendChild(sDiv);
    }
    if (Array.isArray(act.exclusions) && act.exclusions.length) {
      var eDiv = document.createElement("div");
      eDiv.className = "approval-exclusions";
      eDiv.style.fontSize = "0.82rem";
      eDiv.style.marginTop = "0.25rem";
      eDiv.innerHTML = "<strong>" + (ru ? "Исключения:" : "Exclusions:") + "</strong> " + escapeHTML(act.exclusions.join(", "));
      card.appendChild(eDiv);
    }
    if (act.risks) {
      var kDiv = document.createElement("div");
      kDiv.className = "approval-risks muted";
      kDiv.style.fontSize = "0.8rem";
      kDiv.style.marginTop = "0.25rem";
      kDiv.textContent = act.risks;
      card.appendChild(kDiv);
    }
    if (act.decision_guard) {
      var guard = act.decision_guard;
      var dDiv = document.createElement("div");
      dDiv.className = "approval-decision-guard muted";
      dDiv.style.fontSize = "0.8rem";
      dDiv.style.marginTop = "0.3rem";
      var choice = guard.choice || (ru ? "резервная проверка Policy Engine" : "Policy Engine fallback");
      var provider = [guard.provider, guard.model].filter(Boolean).join(" / ");
      dDiv.textContent = (ru ? "Decision Service: " : "Decision Service: ") + choice + (guard.confidence ? " (" + Math.round(guard.confidence * 100) + "%, " + (guard.latency_ms || 0) + " ms)" : "") + (provider ? " · " + provider : "") + (guard.status === "unavailable" ? (ru ? " · используется Policy Engine" : " · Policy Engine fallback") : "");
      card.appendChild(dDiv);
      if (Array.isArray(guard.profiles) && guard.profiles.length) {
        var details = document.createElement("details");
        details.className = "approval-decision-details";
        var summary = document.createElement("summary");
        summary.textContent = ru ? "Детали проверки Decision Service" : "Decision Service details";
        details.appendChild(summary);
        var list = document.createElement("div");
        guard.profiles.forEach(function (item) {
          var line = document.createElement("div");
          line.textContent = item.profile + ": " + (item.choice || item.status) + " · " + Math.round((item.confidence || 0) * 100) + "% · " + (item.applied ? (ru ? "учтено" : "applied") : (ru ? "fallback" : "fallback")) + " · " + (item.latency_ms || 0) + " ms" + (item.model ? " · " + item.model : "");
          list.appendChild(line);
        });
        details.appendChild(list);
        card.appendChild(details);
      }
    }

    function addGrantInput(label, className, value, type) {
      var wrap = document.createElement("label");
      wrap.className = "approval-grant-field text-xs";
      wrap.textContent = label;
      var input = document.createElement("input");
      input.className = className;
      input.type = type || "text";
      input.value = value || "";
      input.autocomplete = "off";
      wrap.appendChild(input);
      scopeFields.appendChild(wrap);
    }
    if (fileScope) {
      var filePlan = document.createElement("div");
      filePlan.className = "approval-grant-scope";
      filePlan.textContent = (ru ? "Операции: " : "Operations: ") + ((act.suggested_commands || []).join(", ")) + "\n" + (ru ? "Каталог: " : "Directory: ") + ((act.suggested_resource_roots || []).join(", ")) + "\n" + (ru ? "Срок: до завершения этой задачи. Путь и операции сформированы системой; разрешение ограничено этим каталогом." : "Duration: until this task ends. The system generated the path and operations; access is confined to this directory.");
      card.appendChild(filePlan);
    } else {
      var scopeFields = document.createElement("div");
      scopeFields.className = "approval-grant-scope";
      addGrantInput(ru ? "Команды для группового разрешения (через запятую)" : "Commands in grouped grant (comma separated)", "approval-grant-commands", (act.suggested_commands || []).join(","));
      addGrantInput(ru ? "Разрешённые корни ресурсов (абсолютные пути)" : "Allowed resource roots (absolute paths)", "approval-grant-roots", (act.suggested_resource_roots || []).join(","));
      addGrantInput(ru ? "Исключения (через запятую)" : "Exclusions (comma separated)", "approval-grant-exclusions", (act.exclusions || []).join(","));
      addGrantInput(ru ? "Срок в минутах (0 = предел режима)" : "Expiry in minutes (0 = mode default)", "approval-grant-expiry", "0", "number");
      card.appendChild(scopeFields);
    }

    var btnRow = document.createElement("div");
    btnRow.className = "toolbar-row approval-actions-row";
    btnRow.style.marginTop = "0.6rem";
    btnRow.style.gap = "0.4rem";
    btnRow.style.flexWrap = "wrap";

    var modes = fileScope ? [
      { mode: "task", cls: "btn btn-primary btn-sm approval-btn-ok", label: ru ? "Подтвердить scope для этой задачи" : "Approve scope for this task" }
    ] : [
      { mode: "once", cls: "btn btn-primary btn-sm approval-btn-ok", label: ru ? "Разрешить один раз" : "Allow once" },
      { mode: "task", cls: "btn btn-sm approval-btn-ok", label: ru ? "Разрешить для текущей задачи" : "Allow for this task" },
      { mode: "session", cls: "btn btn-sm approval-btn-ok", label: ru ? "Разрешить в этой сессии" : "Allow for this session" }
    ];
    if (act.allow_always_eligible) {
      modes.push({ mode: "always", cls: "btn btn-sm approval-btn-ok", label: ru ? "Всегда разрешать действия этого типа" : "Always allow actions of this type" });
    }
    modes.forEach(function (m) {
      var b = document.createElement("button");
      b.type = "button";
      b.className = m.cls;
      b.setAttribute("data-action-id", aid);
      b.setAttribute("data-grant-mode", m.mode);
      b.textContent = m.label;
      btnRow.appendChild(b);
    });

    var noBtn = document.createElement("button");
    noBtn.type = "button";
    noBtn.className = "btn btn-sm approval-btn-no";
    noBtn.setAttribute("data-action-id", aid);
    noBtn.textContent = ru ? "Отклонить" : "Deny";
    btnRow.appendChild(noBtn);
    card.appendChild(btnRow);

    if (!act.allow_always_eligible) {
      var polNote = document.createElement("div");
      polNote.className = "muted";
      polNote.style.fontSize = "0.75rem";
      polNote.style.marginTop = "0.3rem";
      polNote.textContent = ru
        ? "Постоянные разрешения доступны только для допустимых политикой операций с ограниченной областью действия."
        : "Permanent approvals are only available for policy-permitted operations with limited scope.";
      card.appendChild(polNote);
    }
    return card;
  }

  registerCleanup(window.akesChatApprovals.bind(csrfToken, isRU, uiToast, function () {
    if (!convId || !window.EventSource || !msgList) return;
    var contDiv = document.createElement("div");
    contDiv.className = "msg msg-assistant";
    contDiv.setAttribute("data-role", "assistant");
    contDiv.dataset.liveTurn = "1";
    contDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
    contDiv.querySelector(".msg-role").textContent = activeModelLabel();
    msgList.appendChild(contDiv);
    scrollMsgListIfPinned();
    attachStream(contDiv, contDiv.querySelector(".msg-body"), false);
  }));

  function dispatchQueuedTurn() {
    if (!queuedTurnText || !msgInput) return;
    var queuedText = queuedTurnText;
    queuedTurnText = "";
    if (queuedTurnBubble && queuedTurnBubble.parentNode) queuedTurnBubble.remove();
    queuedTurnBubble = null;
    msgInput.value = queuedText;
    msgInput.style.height = "auto";
    window.setTimeout(function () {
      if (!chatForm.isConnected) return;
      if (chatForm.requestSubmit) chatForm.requestSubmit(sendBtn);
      else if (sendBtn) sendBtn.click();
    }, 0);
  }

  function attachStream(aDiv, aBody, reloadOnIdle, uDiv, startedAt) {
    if (!convId || !window.EventSource) return;
    if (streamSource) streamSource.close();

    var accumulated = "";
    var thinkingText = "";
    var thinkStartedAt = 0;
    var waitStartedAt = startedAt || Date.now();
    var thinkCollapsed = false;
    var finished = false;
    var streamRafId = 0;
    var pendingThinkPaint = false;
    var pendingDeltaPaint = false;

    var ru = isRU();
    var secUnit = ru ? "с" : "s";
    var msUnit = ru ? "мс" : "ms";
    var stepCount = 0;
    var currentStatusText = ru ? "Думаю над ответом…" : "Thinking…";

    function humanizeToolLabel(toolName, rawArgs, isDone, ok) {
      var t = String(toolName || "");
      var argHint = "";
      if (rawArgs) {
        try {
          var parsedArgs = typeof rawArgs === "string" ? JSON.parse(rawArgs) : rawArgs;
          if (parsedArgs && typeof parsedArgs === "object") {
            argHint = parsedArgs.query || parsedArgs.path || parsedArgs.url || parsedArgs.title || "";
            if (argHint && String(argHint).length > 42) argHint = String(argHint).slice(0, 42) + "…";
          }
        } catch (_) {}
      }
      var suffix = argHint ? (" «" + argHint + "»") : "";
      var map = ru ? {
        "web.search": isDone ? "Нашёл информацию в сети" : ("Ищу в интернете" + suffix + "…"),
        "web.fetch": isDone ? "Изучил веб-страницу" : ("Открываю страницу" + suffix + "…"),
        "memory.search": isDone ? "Проверил долговременную память" : "Проверяю сохранённую память…",
        "memory.save": isDone ? "Сохранил факт в память" : "Сохраняю важный факт в память…",
        "conversation.search": isDone ? "Проверил историю прошлых чатов" : "Ищу в прошлых диалогах…",
        "conversation.tool_result": isDone ? "Поднял прошлый результат" : "Достаю прошлый результат…",
        "project.read_file": isDone ? ("Прочитал файл" + suffix) : ("Читаю файл" + suffix + "…"),
        "project.list_files": isDone ? "Просмотрел структуру проекта" : "Смотрю файлы проекта…",
        "project.search": isDone ? "Поиск по проекту завершён" : ("Ищу в проекте" + suffix + "…"),
        "project.git_status": isDone ? "Проверил статус Git" : "Проверяю Git-репозиторий…",
        "workspace_create": isDone ? "Рабочая среда готова" : "Готовлю рабочую среду…",
        "file_write": isDone ? "Записал рабочий файл" : "Записываю файл…",
        "file_read": isDone ? "Прочитал рабочий файл" : "Читаю файл…",
        "code_execute": isDone ? (ok ? "Выполнил код" : "Ошибка при запуске кода") : "Выполняю код в песочнице…",
        "parse_document": isDone ? "Разобрал документ" : "Анализирую документ…",
        "analyze_image": isDone ? "Проанализировал изображение" : "Изучаю изображение…",
        "host.diagnostics": isDone ? "Собрал диагностику сервера" : "Проверяю состояние сервера…",
        "file.prepare": isDone ? "Подготовил план операций с файлами" : "Готовлю операции с файлами…",
        "file.execute_workflow": isDone ? "Выполнил файловые операции" : "Выполняю файловые операции…"
      } : {
        "web.search": isDone ? "Searched the web" : ("Searching the web" + suffix + "…"),
        "web.fetch": isDone ? "Read web page" : ("Reading page" + suffix + "…"),
        "memory.search": isDone ? "Checked long-term memory" : "Checking long-term memory…",
        "memory.save": isDone ? "Saved fact to memory" : "Saving fact to memory…",
        "conversation.search": isDone ? "Searched past conversations" : "Searching past conversations…",
        "conversation.tool_result": isDone ? "Retrieved past tool result" : "Retrieving past result…",
        "project.read_file": isDone ? ("Read file" + suffix) : ("Reading file" + suffix + "…"),
        "project.list_files": isDone ? "Inspected project structure" : "Listing project files…",
        "project.search": isDone ? "Searched project files" : ("Searching project" + suffix + "…"),
        "project.git_status": isDone ? "Checked Git status" : "Checking Git status…",
        "workspace_create": isDone ? "Workspace ready" : "Preparing workspace…",
        "file_write": isDone ? "Wrote file" : "Writing file…",
        "file_read": isDone ? "Read file" : "Reading file…",
        "code_execute": isDone ? (ok ? "Code execution finished" : "Code execution failed") : "Running code in sandbox…",
        "parse_document": isDone ? "Parsed document" : "Parsing document…",
        "analyze_image": isDone ? "Analyzed image" : "Analyzing image…",
        "host.diagnostics": isDone ? "Collected server diagnostics" : "Checking server diagnostics…",
        "file.prepare": isDone ? "Prepared file operations" : "Preparing file operations…",
        "file.execute_workflow": isDone ? "Completed file operations" : "Running file operations…"
      };
      if (map[t]) return map[t];
      return isDone ? ((ok ? "Выполнено: " : "Ошибка: ") + t) : ((ru ? "Выполняю: " : "Running: ") + t + "…");
    }

    function humanizeDecisionDiag(dd) {
      var profs = Array.isArray(dd && dd.profiles) ? dd.profiles : [];
      var byName = {};
      profs.forEach(function (p) { if (p && p.profile) byName[p.profile] = p; });
      if (byName.web_search_required && byName.web_search_required.applied && byName.web_search_required.result === "true") {
        return ru ? "Нужны свежие данные — подключаю поиск в сети…" : "Fresh info needed — checking the web…";
      }
      if (byName.tool_routing && byName.tool_routing.applied && byName.tool_routing.result) {
        return humanizeToolLabel(byName.tool_routing.result, null, false, true);
      }
      if (byName.request_intent && byName.request_intent.applied) {
        var intent = byName.request_intent.result;
        if (intent === "plan") return ru ? "Продумываю пошаговый план…" : "Outlining a step-by-step plan…";
        if (intent === "implement" || intent === "execute") return ru ? "Определяю нужные инструменты…" : "Selecting the right tools…";
      }
      return ru ? "Оценил запрос — готовлю ответ…" : "Evaluated request — preparing answer…";
    }

    var statusPill = document.createElement("details");
    statusPill.className = "turn-status-pill is-active";
    statusPill.open = false;
    statusPill.innerHTML =
      '<summary class="turn-status-summary">' +
        '<span class="turn-status-dot" aria-hidden="true"></span>' +
        '<span class="turn-status-text"></span>' +
        '<span class="turn-status-meta muted"></span>' +
      '</summary>' +
      '<div class="turn-status-body">' +
        '<div class="turn-step-list"></div>' +
        '<details class="turn-tech-details" hidden><summary></summary><div class="turn-tech-body"></div></details>' +
      '</div>';
    var statusTextEl = statusPill.querySelector(".turn-status-text");
    var statusMetaEl = statusPill.querySelector(".turn-status-meta");
    var stepListEl = statusPill.querySelector(".turn-step-list");
    var techDetailsEl = statusPill.querySelector(".turn-tech-details");
    var techSummaryEl = techDetailsEl.querySelector("summary");
    var techBodyEl = techDetailsEl.querySelector(".turn-tech-body");
    statusTextEl.textContent = currentStatusText;

    function setLiveStatus(text) {
      if (!text) return;
      currentStatusText = text;
      statusTextEl.textContent = text;
    }

    function openStatusPill() {
      if (finished) return;
      statusPill.hidden = false;
      statusPill.open = true;
    }

    function collapseStatusPill() {
      statusPill.open = false;
      if (typeof thinkEl !== "undefined" && thinkEl) thinkEl.open = false;
    }

    function appendHumanStep(icon, text, stateClass, toolKey, pending) {
      stepCount++;
      openStatusPill();
      var row = document.createElement("div");
      row.className = "turn-step-item" + (stateClass ? " " + stateClass : "");
      if (toolKey) row.dataset.tool = toolKey;
      if (pending) row.dataset.pending = "1";
      var ic = document.createElement("span");
      ic.className = "turn-step-icon";
      ic.textContent = icon;
      var lb = document.createElement("span");
      lb.className = "turn-step-label";
      lb.textContent = text;
      row.appendChild(ic);
      row.appendChild(lb);
      stepListEl.appendChild(row);
      return row;
    }

    var waitTimer = setInterval(function () {
      if (finished) return;
      var splitNow = accumulated ? splitInlineThink(accumulated) : { answer: "", thinking: "", insideThink: false };
      if (splitNow.answer) return;
      var secs = Math.max(1, Math.round((Date.now() - waitStartedAt) / 1000));
      if (thinkingText || splitNow.thinking || splitNow.insideThink) {
        if (!thinkStartedAt) thinkStartedAt = Date.now();
        var tSecs = Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000));
        thinkSummary.textContent = (ru ? "Размышляет… (" : "Thinking… (") + tSecs + secUnit + ")";
        setLiveStatus(ru ? "Размышляю…" : "Thinking…");
      } else if (secs >= 15) {
        setLiveStatus(ru
          ? ("Модель долго отвечает (" + secs + "с) — можно остановить")
          : ("Model is taking a while (" + secs + "s) — you can stop"));
      }
      statusMetaEl.textContent = secs + secUnit;
    }, 1000);

    var thinkEl = document.createElement("details");
    thinkEl.className = "thinking-block";
    // Collapsed by default: reasoning streams in the background while the
    // status pill / answer stay readable. It auto-collapses (already
    // collapsed) when the first answer delta arrives; see delta handler.
    thinkEl.open = false;
    thinkEl.hidden = true;
    thinkEl.innerHTML = '<summary>' + (ru ? "Размышляет…" : "Thinking…") + '</summary><div class="thinking-content"></div>';
    var thinkSummary = thinkEl.querySelector("summary");
    var thinkContent = thinkEl.querySelector(".thinking-content");

    aBody.textContent = "";
    aDiv.classList.add("is-live");
    var typingOverlay = createTypingIndicator(ru ? "Пишу ответ…" : "Writing response…");
    typingOverlay.classList.add("typing-overlay");
    typingOverlay.hidden = true;
    aDiv.insertBefore(typingOverlay, aBody);
    statusPill.querySelector(".turn-status-body").insertBefore(thinkEl, techDetailsEl);
    aDiv.insertBefore(statusPill, aBody);
    scrollMsgListIfPinned();

    function cancelStreamPaint() {
      if (streamRafId) {
        cancelAnimationFrame(streamRafId);
        streamRafId = 0;
      }
      pendingThinkPaint = false;
      pendingDeltaPaint = false;
    }

    function flushStreamPaint() {
      streamRafId = 0;
      var updated = false;
      var split = accumulated ? splitInlineThink(accumulated) : { answer: "", thinking: "", insideThink: false };
      var combinedThink = [thinkingText, split.thinking].filter(Boolean).join("\n\n");
      if (pendingThinkPaint || (pendingDeltaPaint && combinedThink)) {
        pendingThinkPaint = false;
        if (combinedThink && combinedThink !== lastPaintedThink) {
          lastPaintedThink = combinedThink;
          thinkEl.hidden = false;
          thinkContent.textContent = combinedThink;
          if (thinkContent.scrollHeight - thinkContent.scrollTop - thinkContent.clientHeight < 60) {
            thinkContent.scrollTop = thinkContent.scrollHeight;
          }
          updated = true;
        }
      }
      if (pendingDeltaPaint) {
        pendingDeltaPaint = false;
        if (split.answer !== lastPaintedAnswer) {
          lastPaintedAnswer = split.answer;
          if (!aDiv.dataset.scopeId) aDiv.dataset.scopeId = nextStreamScope();
          aBody.innerHTML = split.answer ? renderSafeMarkdown(split.answer, aDiv.dataset.scopeId) : "";
          if (!split.answer) aBody.classList.remove("streaming-cursor");
          typingOverlay.hidden = !split.answer;
          updated = true;
        }
      }
      if (updated) scrollMsgListIfPinned();
    }

    function scheduleStreamPaint() {
      if (streamRafId) return;
      streamRafId = requestAnimationFrame(flushStreamPaint);
    }

    function cleanupUI() {
      lastTurnFinishedAt = Date.now();
      cancelStreamPaint();
      clearInterval(waitTimer);
      activeTypingCleanup = null;
      statusPill.classList.remove("is-active");
      aDiv.classList.remove("is-live");
      typingOverlay.hidden = true;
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
        statusPill.hidden = true;
        aBody.textContent = ru ? "Остановлено пользователем." : "Stopped by user.";
      }
    };

    var lastPaintedAnswer = null;
    var lastPaintedThink = null;
    var streamSeqCounter = 0;
    function nextStreamScope() {
      streamSeqCounter++;
      return "live-" + streamSeqCounter;
    }

    var reconnectAttempts = 0;
    var lastSeenSeq = 0;
    streamSource = new EventSource("/api/conversations/" + convId + "/stream");
    streamSource.onopen = function () {
      if (reconnectAttempts > 0) {
        reconnectAttempts = 0;
        if (!finished) {
          statusPill.hidden = false;
          setLiveStatus(accumulated ? (ru ? "Пишу ответ…" : "Writing response…") : (ru ? "Поток восстановлен…" : "Stream reconnected…"));
        }
      }
    };
    streamSource.onmessage = function (e) {
      var ev = JSON.parse(e.data);
      if (ev.seq && ev.seq <= lastSeenSeq) return;
      if (ev.seq) lastSeenSeq = ev.seq;
      if (reconnectAttempts > 0) reconnectAttempts = 0;
      if (ev.type === "user_saved" && ev.msg_id && uDiv) {
        appendMsgActions(uDiv, "user", ev.msg_id);
        scrollMsgListIfPinned();
      } else if (ev.type === "decision_diag" && ev.decision_diag) {
        var dd = ev.decision_diag;
        var profs = Array.isArray(dd.profiles) ? dd.profiles : [];
        var appliedCount = profs.filter(function (p) { return p.applied; }).length;
        var modelLabel = dd.model || dd.provider || "none";
        var fbTag = dd.fallback_reason ? " · fallback" : "";
        var humanLine = humanizeDecisionDiag(dd);
        setLiveStatus(humanLine);
        appendHumanStep("✦", humanLine.replace(/…$/, ""), "is-info");

        techSummaryEl.textContent = "Decision: " + modelLabel + " · " + appliedCount + "/" + profs.length + (ru ? " прим." : " applied") + " · " + (dd.total_latency_ms || 0) + msUnit + fbTag;
        var rowsHtml = '<div style="margin-top:0.25rem;">' +
          '<strong>' + (ru ? "Провайдер:" : "Provider:") + '</strong> ' + escapeHTML(dd.provider || "none") +
          ' | <strong>' + (ru ? "Модель:" : "Model:") + '</strong> ' + escapeHTML(dd.model || "-") +
          ' | <strong>' + (ru ? "Режим:" : "Mode:") + '</strong> ' + escapeHTML(dd.router_mode || "-") +
          '</div>';
        if (dd.fallback_reason) {
          rowsHtml += '<div style="color:var(--warning);margin-top:0.15rem;"><strong>Fallback:</strong> ' + escapeHTML(dd.fallback_reason) + '</div>';
        }
        if (profs.length) {
          rowsHtml += '<div style="margin-top:0.25rem;display:grid;gap:0.15rem;">';
          profs.forEach(function (p) {
            var stateTag = p.applied ? "applied" : ("ignored: " + (p.ignored_reason || p.status));
            var confStr = Number.isFinite(p.confidence) ? p.confidence.toFixed(2) : "-";
            rowsHtml += '<div class="mono" style="font-size:0.74rem;">' +
              escapeHTML(p.profile) + ' → <strong>' + escapeHTML(p.result || "-") + '</strong>' +
              ' (conf ' + confStr + ', ' + (p.latency_ms || 0) + msUnit + ', ' + escapeHTML(stateTag) + ')' +
              (p.fallback ? (' [fb: ' + escapeHTML(p.fallback) + ']') : '') +
              '</div>';
          });
          rowsHtml += '</div>';
        }
        techBodyEl.innerHTML += rowsHtml;
        techDetailsEl.hidden = false;
        scrollMsgListIfPinned();
      } else if (ev.type === "thinking") {
        if (!thinkStartedAt) thinkStartedAt = Date.now();
        statusPill.hidden = false;
        thinkEl.hidden = false;
        setLiveStatus(ru ? "Размышляю…" : "Thinking…");
        thinkingText += ev.content || "";
        var secs = Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000));
        thinkSummary.textContent = (ru ? "Размышляет… (" : "Thinking… (") + secs + secUnit + ")";
        pendingThinkPaint = true;
        scheduleStreamPaint();
      } else if (ev.type === "delta") {
        accumulated += ev.content || "";
        var deltaSplit = splitInlineThink(accumulated);
        var hasDeltaThink = Boolean(thinkingText || deltaSplit.thinking || deltaSplit.insideThink);
        if (hasDeltaThink && !thinkStartedAt) thinkStartedAt = Date.now();
        if (!deltaSplit.answer) {
          if (hasDeltaThink) {
            statusPill.hidden = false;
            setLiveStatus(ru ? "Размышляю…" : "Thinking…");
          } else if (!stepCount) {
            statusPill.hidden = true;
          }
        } else {
          if (stepCount > 0 || hasDeltaThink) {
            statusPill.hidden = false;
            setLiveStatus(ru ? "Пишу ответ…" : "Writing response…");
          } else {
            statusPill.hidden = true;
          }
          aBody.classList.add("streaming-cursor");
          // Answer streaming has started: collapse the whole progress
          // block (pill + reasoning) so it does not occupy the viewport
          // above the streamed answer. User can re-open it via summary.
          if (!thinkCollapsed) {
            thinkCollapsed = true;
            collapseStatusPill();
            if (hasDeltaThink) {
              var totalSecs = Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000));
              thinkSummary.textContent = (ru ? "Мысли (" : "Thoughts (") + totalSecs + secUnit + ")";
            }
          }
        }
        pendingDeltaPaint = true;
        scheduleStreamPaint();
      } else if (ev.type === "replace") {
        cancelStreamPaint();
        accumulated = ev.content || "";
        var repSplit = splitInlineThink(accumulated);
        aBody.innerHTML = repSplit.answer ? renderSafeMarkdown(repSplit.answer, aDiv.dataset.scopeId || "live-replace") : "";
        if (!repSplit.answer) aBody.classList.remove("streaming-cursor");
      } else if (ev.type === "progress") {
        var stages = document.documentElement.lang === "ru" ? {
          vision: "Анализирую изображение…", video_frame: "Анализирую кадр…", document: "Обрабатываю документ…",
          asr: "Распознаю речь…", rate_limit: "Жду квоту API…", answer: "Формулирую ответ…",
          routing: "Выбираю маршрут ответа…", retry: "Уточняю ответ…", web_search: "Ищу в интернете…", steer: "Учитываю корректировку…"
        } : {
          vision: "Analyzing image…", video_frame: "Analyzing video frame…", document: "Processing document…",
          asr: "Transcribing audio…", rate_limit: "Waiting for API quota…", answer: "Generating response…",
          routing: "Selecting response route…", retry: "Retrying response…", web_search: "Searching the web…", steer: "Applying steering…"
        };
        if (stages[ev.tool]) {
          setLiveStatus(stages[ev.tool]);
          scrollMsgListIfPinned();
        }
      } else if (ev.type === "activity_step") {
        var rawStep = String(ev.content || "").replace(/\s+/g, " ").trim();
        if (rawStep) {
          var shortStep = rawStep.length > 110 ? rawStep.slice(0, 110) + "…" : rawStep;
          setLiveStatus(shortStep);
          appendHumanStep("💡", rawStep, "is-plan");
          scrollMsgListIfPinned();
        }
      } else if (ev.type === "approval_required") {
        var appr = ev.approval;
        if (!appr && ev.raw_payload) {
          try { appr = JSON.parse(ev.raw_payload); } catch (_) {}
        }
        if (appr) {
          var card = createApprovalCard(appr);
          if (card) aBody.parentNode.appendChild(card);
          scrollMsgListIfPinned();
          sendDesktopNotification(
            ru ? "AKES · требуется подтверждение" : "AKES · approval required",
            appr.command || appr.summary || (ru ? "Откройте чат для подтверждения действия." : "Open chat to confirm action."),
            "akes-approval-" + convId
          );
        }
      } else if (ev.type === "tool_start") {
        statusPill.hidden = false;
        var startMsg = humanizeToolLabel(ev.tool, ev.args, false, true);
        setLiveStatus(startMsg);
        appendHumanStep("◌", startMsg, "is-running", ev.tool || "", true);
        scrollMsgListIfPinned();
      } else if (ev.type === "tool_result") {
        statusPill.hidden = false;
        var pendingRow = null;
        var rows = stepListEl.querySelectorAll('[data-pending="1"]');
        for (var ri = rows.length - 1; ri >= 0; ri--) {
          if (rows[ri].dataset.tool === (ev.tool || "")) { pendingRow = rows[ri]; break; }
        }
        var isToolOK = Boolean(ev.ok);
        if (ev.tool === "code_execute") {
          var stTag = ev.status || (isToolOK ? "completed" : "failed");
          if (stTag !== "completed" || (Number.isFinite(ev.exit_code) && ev.exit_code !== 0)) {
            isToolOK = false;
          }
        }
        var durStr = Number.isFinite(ev.duration_ms) ? (" · " + ev.duration_ms + " " + msUnit) : "";
        var doneLabel = humanizeToolLabel(ev.tool, null, true, isToolOK) + durStr;
        if (ev.error && !isToolOK) {
          doneLabel += " — " + String(ev.error).slice(0, 120);
        }
        var rDiv = pendingRow || appendHumanStep(isToolOK ? "✓" : "✕", doneLabel, "");
        delete rDiv.dataset.pending;
        rDiv.className = "tool-step " + (isToolOK ? "status-ok" : "status-err");
        rDiv.querySelector(".turn-step-icon").textContent = isToolOK ? "✓" : "✕";
        rDiv.querySelector(".turn-step-label").textContent = doneLabel;
        if (Array.isArray(ev.artifacts) && ev.artifacts.length > 0) {
          appendArtifactChips(aDiv, aBody, ev.artifacts);
        }
        setLiveStatus(ru ? "Обрабатываю результат…" : "Processing result…");
        scrollMsgListIfPinned();
      } else if (ev.type === "tool_output") {
        var oLine = String(ev.content || "").replace(/\s+/g, " ").trim();
        if (oLine) {
          if (oLine.length > 140) oLine = oLine.slice(0, 140) + "…";
          appendHumanStep("›", (ev.tool || "tool") + ": " + oLine, "is-output");
          scrollMsgListIfPinned();
        }
      } else if (ev.type === "done") {
        finished = true;
        flushStreamPaint();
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
          dispatchQueuedTurn();
          return;
        }
        // Terminal content is the server's authoritative, persisted turn result.
        // It must replace a locally accumulated stream that may have missed deltas.
        var doneSource = terminalAssistantContent(ev);
        var doneSplit = splitInlineThink(doneSource);
        var finalThink = [thinkingText, doneSplit.thinking].filter(Boolean).join("\n\n");
        aBody.innerHTML = doneSplit.answer ? renderSafeMarkdown(doneSplit.answer, ev.msg_id || aDiv.dataset.scopeId || "live-done") : "";
        if (finalThink) {
          thinkEl.hidden = false;
          thinkEl.open = false;
          thinkContent.textContent = finalThink;
        }
        if (Array.isArray(ev.artifacts) && ev.artifacts.length > 0) {
          appendArtifactChips(aDiv, aBody, ev.artifacts);
        }
        if (!doneSplit.answer && !aBody.textContent.trim()) {
          aBody.textContent = emptyAssistantCompletionText(ru);
          aBody.classList.add("muted");
        }
        if (!aDiv.hasAttribute("data-created-at")) aDiv.setAttribute("data-created-at", new Date().toISOString());
        var doneSecs = thinkStartedAt ? Math.max(1, Math.round((Date.now() - thinkStartedAt) / 1000)) : 1;
        if (finalThink) {
          thinkEl.hidden = false;
          thinkEl.open = false;
          thinkSummary.textContent = (ru ? "Мысли (" : "Thoughts (") + doneSecs + secUnit + ")";
        }
        var totalDurSec = ((Date.now() - waitStartedAt) / 1000).toFixed(1);
        if (stepCount > 0 || finalThink) {
          statusPill.hidden = false;
          statusPill.classList.add("is-done");
          // Collapsed by default on completion: summary stays visible,
          // steps/thinking expand only on user click.
          collapseStatusPill();
          if (stepCount > 0 && finalThink) {
            setLiveStatus(ru
              ? ("Готово · шагов: " + stepCount + " · мысли")
              : ("Done · " + stepCount + (stepCount === 1 ? " step" : " steps") + " · thoughts"));
          } else if (stepCount > 0) {
            setLiveStatus(ru
              ? ("Готово · шагов: " + stepCount)
              : ("Done · " + stepCount + (stepCount === 1 ? " step" : " steps")));
          } else {
            setLiveStatus(ru
              ? ("Мысли (" + doneSecs + secUnit + ")")
              : ("Thoughts (" + doneSecs + secUnit + ")"));
          }
          statusMetaEl.textContent = totalDurSec + secUnit;
        } else {
          statusPill.hidden = true;
        }
        appendMsgActions(aDiv, "assistant", ev.msg_id || "live", Date.now() - waitStartedAt);
        scrollMsgListIfPinned();
        var doneSnippet = doneSplit.answer || doneSource;
        if (doneSnippet) {
          sendDesktopNotification(
            activeModelLabel() + (ru ? " · ответ готов" : " · response ready"),
            doneSnippet,
            "akes-conv-" + convId
          );
        }
        streamSource.close();
        cleanupUI();
        dispatchQueuedTurn();
        syncCrossDevice();
      } else if (ev.type === "idle") {
        if (reloadOnIdle) {
          finished = true;
          streamSource.close();
          window.location.reload();
        } else {
          finished = true;
          delete aDiv.dataset.liveTurn;
          aDiv.dataset.interruptedLive = "1";
          var idleNote = ru
            ? "Поток подключился после завершения запроса. Восстанавливаю сохранённый ответ…"
            : "The stream connected after the request ended. Restoring the saved response…";
          var idleSplit = accumulated ? splitInlineThink(accumulated) : { answer: "" };
          if (idleSplit.answer) {
            aBody.innerHTML = renderSafeMarkdown(idleSplit.answer, aDiv.dataset.scopeId || "live-idle");
            aBody.appendChild(createStreamErrorCard(ru ? "Восстановление ответа" : "Restoring response", idleNote));
          } else {
            aBody.textContent = idleNote;
          }
          streamSource.close();
          cleanupUI();
          dispatchQueuedTurn();
          syncCrossDevice();
        }
      } else if (ev.type === "error") {
        finished = true;
        flushStreamPaint();
        delete aDiv.dataset.liveTurn;
        aDiv.dataset.errorLive = "1";
        if (!stepCount) statusPill.hidden = true;
        var errText = (ru ? "Ошибка: " : "Error: ") + (ev.error || "unknown");
        var errSplit = accumulated ? splitInlineThink(accumulated) : { answer: "" };
        if (errSplit.answer) {
          aBody.innerHTML = renderSafeMarkdown(errSplit.answer, aDiv.dataset.scopeId || "live-err");
          aBody.appendChild(createStreamErrorCard(ru ? "Ошибка ответа" : "Response error", ev.error || "unknown"));
        } else {
          aBody.appendChild(createStreamErrorCard(ru ? "Ошибка ответа" : "Response error", ev.error || "unknown"));
        }
        sendDesktopNotification(
          "AKES · " + (ru ? "ошибка ответа" : "response error"),
          ev.error || "unknown",
          "akes-conv-" + convId
        );
        streamSource.close();
        cleanupUI();
        dispatchQueuedTurn();
        syncCrossDevice();
      }
    };
    streamSource.onerror = function () {
      if (finished) return;
      if (navigator.onLine !== false && streamSource && streamSource.readyState === 0 && reconnectAttempts < 6) {
        reconnectAttempts++;
        statusPill.hidden = false;
        setLiveStatus(ru
          ? ("Переподключаю поток (" + reconnectAttempts + "/6)…")
          : ("Reconnecting stream (" + reconnectAttempts + "/6)…"));
        return;
      }
      delete aDiv.dataset.liveTurn;
      if (streamSource) streamSource.close();
      cleanupUI();
      lastTurnFinishedAt = 0;
      if (reloadOnIdle) {
        window.location.reload();
        return;
      }
      aDiv.dataset.interruptedLive = "1";
      var interruptedText = navigator.onLine === false
        ? (ru ? "Поток ответа прерван: нет сети. Проверяю, завершился ли запрос…" : "Response stream interrupted: offline. Checking whether the request finished…")
        : (ru ? "Поток ответа прерван. Проверяю, завершился ли запрос…" : "Response stream interrupted. Checking whether the request finished…");
      var errOnSplit = accumulated ? splitInlineThink(accumulated) : { answer: "" };
      if (errOnSplit.answer) {
        aBody.innerHTML = renderSafeMarkdown(errOnSplit.answer, aDiv.dataset.scopeId || "live-interrupted");
        aBody.appendChild(createStreamErrorCard(ru ? "Поток прерван" : "Stream interrupted", interruptedText));
      } else {
        aBody.appendChild(createStreamErrorCard(ru ? "Поток прерван" : "Stream interrupted", interruptedText));
      }
      if (navigator.onLine !== false && document.visibilityState === "visible") {
        setTimeout(syncCrossDevice, 1200);
      }
    };
  }

  function activeModelLabel() {
    var m = document.getElementById("akes-chat-model");
    return (m && m.value) ? m.value : "AKES";
  }

  function appendArtifactChips(msgEl, bodyEl, artifacts) {
    if (!msgEl || !Array.isArray(artifacts) || artifacts.length === 0) return;
    var strip = msgEl.querySelector(".msg-artifacts");
    if (!strip) {
      strip = document.createElement("div");
      strip.className = "msg-atts msg-artifacts";
      if (bodyEl && bodyEl.parentNode === msgEl) {
        if (bodyEl.nextSibling) {
          msgEl.insertBefore(strip, bodyEl.nextSibling);
        } else {
          msgEl.appendChild(strip);
        }
      } else {
        msgEl.appendChild(strip);
      }
    }
    artifacts.forEach(function (art) {
      if (!art || !art.artifact_id) return;
      if (strip.querySelector('[data-artifact-id="' + CSS.escape(art.artifact_id) + '"]')) return;
      var url = art.download_url || ("/artifacts/" + encodeURIComponent(art.artifact_id));
      if (art.is_image) {
        var imgLink = document.createElement("a");
        imgLink.href = url;
        imgLink.target = "_blank";
        imgLink.className = "msg-att-link";
        imgLink.title = art.filename || "artifact";
        var img = document.createElement("img");
        img.src = url;
        img.alt = art.filename || "artifact";
        img.className = "msg-att-img";
        img.loading = "lazy";
        imgLink.appendChild(img);
        strip.appendChild(imgLink);
      }
      var chip = document.createElement("a");
      chip.href = url + "?download=1";
      chip.setAttribute("download", art.safe_name || art.filename || "artifact");
      chip.className = "att-chip msg-artifact-chip";
      chip.dataset.artifactId = art.artifact_id;
      chip.title = (art.filename || "") + (art.mime_type ? " (" + art.mime_type + ")" : "");
      var nameSpan = document.createElement("span");
      nameSpan.textContent = "📎 " + (art.filename || art.safe_name || "artifact");
      var metaSpan = document.createElement("span");
      metaSpan.className = "msg-artifact-meta mono";
      metaSpan.textContent = Number.isFinite(art.size_bytes) ? (art.size_bytes + " B") : "";
      chip.appendChild(nameSpan);
      chip.appendChild(metaSpan);
      strip.appendChild(chip);
    });
  }

  if (chatForm.getAttribute("data-running") === "1" && window.EventSource) {
    var reconnDiv = document.createElement("div");
    reconnDiv.className = "msg msg-assistant";
    reconnDiv.setAttribute("data-role", "assistant");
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
        dispatchQueuedTurn();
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
        document.querySelectorAll('[data-tool-toggle="' + group + '"]').forEach(function (b) {
          b.classList.toggle("active", nextOn);
          b.setAttribute("aria-pressed", nextOn ? "true" : "false");
        });
        document.querySelectorAll('[data-tool-quick="' + group + '"]').forEach(function (chip) {
          chip.classList.toggle("active", nextOn);
          chip.setAttribute("aria-pressed", nextOn ? "true" : "false");
        });
        updateToolsBadge();
        showToast((group === "web" ? "Веб-поиск " : "Доступ к хосту ") + (nextOn ? "включён" : "выключен"));
      }).catch(function (err) {
        uiToast((isRU() ? "Ошибка переключения: " : "Toggle error: ") + err.message, "error");
      });
    });
  });

  if (!document.body.dataset.toolQuickBound) {
    document.body.dataset.toolQuickBound = "1";
    document.addEventListener("click", function (evt) {
      var quick = evt.target.closest("[data-tool-quick]");
      if (!quick || quick.disabled) return;
      evt.preventDefault();
      var group = quick.getAttribute("data-tool-quick");
      var target = document.querySelector('#akes-tools-menu [data-tool-toggle="' + group + '"]');
      if (target) target.click();
    });
  }

  var copyConvBtn = document.getElementById("akes-copy-conv-btn");
  if (copyConvBtn && msgList) {
    copyConvBtn.addEventListener("click", function () {
      var parts = [];
      msgList.querySelectorAll(".msg").forEach(function (msgEl) {
        if (msgEl.classList.contains("msg-intermediate") || msgEl.dataset.intermediate === "1" || msgEl.classList.contains("msg-tool")) return;
        var role = msgEl.getAttribute("data-role") || (msgEl.classList.contains("msg-user") ? "user" : (msgEl.classList.contains("msg-assistant") ? "assistant" : ""));
        if (!role) return;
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
      cur.remove();
      cur = next;
    }
  }

  function startLiveAssistantReply(userCard) {
    var aDiv = document.createElement("div");
    aDiv.className = "msg msg-assistant";
    aDiv.setAttribute("data-role", "assistant");
    aDiv.dataset.liveTurn = "1";
    aDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
    aDiv.querySelector(".msg-role").textContent = activeModelLabel();
    var regenTyping = createTypingIndicator(isRU() ? "Перегенерация…" : "Regenerating…");
    regenTyping.classList.add("typing-overlay");
    aDiv.insertBefore(regenTyping, aDiv.querySelector(".msg-body"));
    msgList.appendChild(aDiv);
    var aBody = aDiv.querySelector(".msg-body");
    resetMsgListPin();
    sendBtn.disabled = true;
    sendBtn.hidden = true;
    if (stopBtn) stopBtn.hidden = false;
    attachStream(aDiv, aBody, false, userCard || null, Date.now());
  }

  function msgRootFor(el) {
    if (!el) return null;
    var direct = el.closest ? el.closest(".msg") : null;
    if (direct) {
      if (direct.parentNode && direct.parentNode.classList && direct.parentNode.classList.contains("msg-wrap")) {
        return direct.parentNode;
      }
      return direct;
    }
    // Actions live BELOW the bubble inside .msg-wrap (outside .msg), so a
    // detached action button has no .msg ancestor. Resolve via wrapper.
    var wrap = el.closest ? el.closest(".msg-wrap") : null;
    return wrap;
  }

  function msgCardFor(el) {
    if (!el) return null;
    var direct = el.closest ? el.closest(".msg") : null;
    if (direct) return direct;
    var wrap = el.closest ? el.closest(".msg-wrap") : null;
    return wrap ? wrap.querySelector(".msg") : null;
  }

  function removeMsgActionsDeep(rootEl) {
    if (!rootEl) return;
    rootEl.querySelectorAll(".msg-actions").forEach(function (el) { el.remove(); });
    var card = rootEl.classList && rootEl.classList.contains("msg") ? rootEl : rootEl.querySelector(".msg");
    if (card) card.querySelectorAll(".msg-actions").forEach(function (el) { el.remove(); });
  }

  function unwrapMsgWrap(msgEl) {
    if (!msgEl || !msgEl.parentNode || !msgEl.parentNode.classList || !msgEl.parentNode.classList.contains("msg-wrap")) return;
    var wrap = msgEl.parentNode;
    wrap.parentNode.insertBefore(msgEl, wrap);
    wrap.remove();
  }

  if (msgList && convId) {
    msgList.addEventListener("click", function (evt) {
      var expandBtn = evt.target.closest(".msg-expand-btn");
      if (expandBtn) {
        var expandCard = expandBtn.closest(".msg-user");
        if (expandCard) {
          var expanded = !expandCard.classList.contains("msg-expanded");
          setMsgExpandState(expandCard, expanded);
          var expandKey = userMsgCollapseKey(expandCard);
          if (expandKey !== "") {
            if (expanded) {
              expandedUserMsgIDs.add(expandKey);
            } else {
              expandedUserMsgIDs.delete(expandKey);
            }
          }
          if (typeof scheduleJumpRailSync === "function") scheduleJumpRailSync();
        }
        return;
      }

      var copyBtn = evt.target.closest("[data-msg-copy]");
      if (copyBtn) {
        var msgEl = msgCardFor(copyBtn);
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
            removeMessagesFrom(msgRootFor(delBtn), true);
            uiToast(isRU() ? "Удалено" : "Deleted", "success");
          }).catch(function (err) { uiToast((isRU() ? "Ошибка удаления: " : "Delete error: ") + err.message, "error"); });
        });
        return;
      }

      var retryBtn = evt.target.closest("[data-msg-retry]");
      if (retryBtn) {
        var retryId = retryBtn.getAttribute("data-msg-retry");
        var retryCard = msgCardFor(retryBtn);
        var retryRoot = msgRootFor(retryBtn);
        var retryActions = retryCard && retryCard.querySelectorAll ? retryCard.querySelectorAll(".msg-act-btn") : [];
        retryBtn.disabled = true;
        retryBtn.classList.add("is-loading");
        retryBtn.setAttribute("aria-busy", "true");
        retryActions.forEach(function (b) { if (b !== retryBtn) b.disabled = true; });
        fetch("/api/conversations/" + encodeURIComponent(convId) + "/messages/" + encodeURIComponent(retryId) + "/retry", {
          method: "POST",
          headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() },
          credentials: "same-origin",
        }).then(function (r) {
          if (!r.ok) {
            return r.json().catch(function () { return {}; }).then(function (d) {
              throw new Error((d && d.error) || ("HTTP " + r.status));
            });
          }
          var isAssistant = retryCard && retryCard.classList.contains("msg-assistant");
          var targetUserCard = isAssistant ? null : retryCard;
          if (!isAssistant && retryCard) {
            retryCard.removeAttribute("data-msg-id");
            removeMsgActionsDeep(retryRoot);
            unwrapMsgWrap(retryCard);
          } else if (isAssistant && retryCard) {
            var prevEl = retryCard.previousElementSibling;
            while (prevEl && !prevEl.classList.contains("msg-user") && !(prevEl.classList.contains("msg-wrap") && prevEl.querySelector(".msg-user"))) {
              prevEl = prevEl.previousElementSibling;
            }
            if (prevEl) {
              var prevUser = prevEl.classList.contains("msg-user") ? prevEl : prevEl.querySelector(".msg-user");
              if (prevUser) {
                prevUser.removeAttribute("data-msg-id");
                removeMsgActionsDeep(prevEl);
                unwrapMsgWrap(prevUser);
                targetUserCard = prevUser;
              }
            }
          }
          removeMessagesFrom(retryRoot || retryCard, isAssistant);
          retryBtn.classList.remove("is-loading");
          retryBtn.removeAttribute("aria-busy");
          startLiveAssistantReply(targetUserCard);
        }).catch(function (err) {
          retryBtn.disabled = false;
          retryBtn.classList.remove("is-loading");
          retryBtn.removeAttribute("aria-busy");
          retryActions.forEach(function (b) { b.disabled = false; });
          uiToast((isRU() ? "Ошибка повтора: " : "Retry error: ") + err.message, "error");
        });
        return;
      }

      var editBtn = evt.target.closest("[data-msg-edit]");
      if (editBtn) {
        var editId = editBtn.getAttribute("data-msg-edit");
        var card = msgCardFor(editBtn);
        var bEl = card ? card.querySelector(".msg-body") : null;
        if (!card || !bEl || card.querySelector(".msg-edit-box")) return;
        var origText = bEl.textContent || "";
        bEl.hidden = true;
        card.hidden = true;
        if (card.parentNode && card.parentNode.classList.contains("msg-wrap")) {
          card.parentNode.classList.add("is-editing");
        }
        var box = document.createElement("div");
        box.className = "msg-edit-box";
        var ta = document.createElement("textarea");
        ta.className = "textarea";
        ta.rows = Math.min(10, Math.max(3, origText.split("\n").length + 1));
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
        if (card.parentNode && card.parentNode.classList && card.parentNode.classList.contains("msg-wrap")) {
          card.parentNode.appendChild(box);
        } else {
          card.appendChild(box);
        }
        ta.focus();
        cancelBtn.addEventListener("click", function () {
          box.remove();
          if (card.parentNode && card.parentNode.classList.contains("msg-wrap")) {
            card.parentNode.classList.remove("is-editing");
          }
          bEl.hidden = false;
          card.hidden = false;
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
            if (card.parentNode && card.parentNode.classList.contains("msg-wrap")) {
              card.parentNode.classList.remove("is-editing");
            }
            bEl.textContent = nextText;
            bEl.hidden = false;
            card.hidden = false;
            card.removeAttribute("data-msg-id");
            var editRoot = msgRootFor(card);
            removeMsgActionsDeep(editRoot);
            unwrapMsgWrap(card);
            removeMessagesFrom(editRoot || card, false);
            startLiveAssistantReply(card);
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

  function restorePopoverPortal(pop) {
    if (pop && pop._origParent && pop.parentNode !== pop._origParent) {
      if (pop._origNextSibling && pop._origNextSibling.parentNode === pop._origParent) {
        pop._origParent.insertBefore(pop, pop._origNextSibling);
      } else {
        pop._origParent.appendChild(pop);
      }
    }
  }

  function closeAllPopovers(except) {
    document.querySelectorAll(".composer-popover").forEach(function (pop) {
      if (pop === except) return;
      pop.hidden = true;
      pop.style.top = "";
      pop.style.maxHeight = "";
      pop.style.marginLeft = "";
      restorePopoverPortal(pop);
      var wrap = pop.closest(".popover-wrap");
      var trig = pop._portalTrigger || (wrap ? wrap.querySelector("[aria-expanded]") : null);
      if (trig) trig.setAttribute("aria-expanded", "false");
    });
    if (!except) {
      document.querySelectorAll(".chat-topbar.popover-open").forEach(function (tb) {
        tb.classList.remove("popover-open");
      });
    }
  }

  function positionTopbarPopover(trig, pop) {
    if (!trig || !pop) return;
    var topbar = trig.closest(".chat-topbar, .workspace-header") || document.querySelector(".chat-topbar, .workspace-header");
    if (topbar) topbar.classList.add("popover-open");
    if (window.innerWidth <= 820) {
      if (!pop._origParent) {
        pop._origParent = pop.parentNode;
        pop._origNextSibling = pop.nextSibling;
      }
      pop._portalTrigger = trig;
      var rect = trig.getBoundingClientRect();
      var topPx = Math.max(52, Math.round(rect.bottom + 6));
      if (pop.parentNode !== document.body) {
        document.body.appendChild(pop);
      }
      pop.style.top = topPx + "px";
      pop.style.maxHeight = Math.max(180, Math.round(window.innerHeight - topPx - 14)) + "px";
    } else {
      restorePopoverPortal(pop);
      pop.style.top = "";
      pop.style.maxHeight = "";
      pop.style.marginLeft = "";
      // Clamp to viewport: anchored popovers near the right edge (model
      // picker) would otherwise overflow past the screen.
      try {
        var r = pop.getBoundingClientRect();
        if (r.right > window.innerWidth - 8) {
          pop.style.marginLeft = (window.innerWidth - 8 - r.right) + "px";
        } else if (r.left < 8) {
          pop.style.marginLeft = (8 - r.left) + "px";
        }
      } catch (_) {}
    }
  }

  (function initProjectPicker() {
    var wrap = document.getElementById("akes-project-wrap");
    var btn = document.getElementById("akes-project-btn");
    var pop = wrap ? wrap.querySelector(".project-popover") : null;
    if (!wrap || !btn || !pop) return;
    var projSel = document.getElementById("akes-project-select") || document.getElementById("akes-welcome-project");
    var projForm = document.getElementById("akes-project-form");
    var emptyLabel = btn.getAttribute("data-empty-label") || (isRU() ? "Выбрать проект" : "Select project");

    function updateProjectButton(projId, projLabel) {
      var nameSpan = btn.querySelector(".project-trigger-name");
      if (projId && projLabel) {
        btn.classList.add("has-project");
        btn.title = projLabel;
        btn.setAttribute("aria-label", projLabel);
        if (!nameSpan) {
          nameSpan = document.createElement("span");
          nameSpan.className = "project-trigger-name";
          btn.appendChild(nameSpan);
        }
        nameSpan.textContent = projLabel;
      } else {
        btn.classList.remove("has-project");
        btn.title = emptyLabel;
        btn.setAttribute("aria-label", emptyLabel);
        if (nameSpan) nameSpan.remove();
      }
      pop.querySelectorAll("[data-project-opt]").forEach(function (optBtn) {
        var isActive = (optBtn.getAttribute("data-project-opt") || "") === (projId || "");
        optBtn.classList.toggle("active", isActive);
        optBtn.setAttribute("aria-selected", isActive ? "true" : "false");
        var spans = optBtn.querySelectorAll("span");
        if (isActive && spans.length < 2) {
          var chk = document.createElement("span");
          chk.textContent = "✓";
          optBtn.appendChild(chk);
        } else if (!isActive && spans.length > 1) {
          spans[spans.length - 1].remove();
        }
      });
    }

    wrap._syncProjectUI = updateProjectButton;
    btn._popoverEl = pop;
    pop._portalTrigger = btn;

    btn.addEventListener("click", function (evt) {
      evt.stopPropagation();
      var willOpen = pop.hidden;
      closeAllPopovers(willOpen ? pop : null);
      pop.hidden = !willOpen;
      btn.setAttribute("aria-expanded", willOpen ? "true" : "false");
      if (willOpen) positionTopbarPopover(btn, pop);
    });

    pop.querySelectorAll("[data-project-opt]").forEach(function (optBtn) {
      optBtn.addEventListener("click", function (evt) {
        evt.stopPropagation();
        var pid = optBtn.getAttribute("data-project-opt") || "";
        var label = optBtn.getAttribute("data-project-label") || "";
        if (projSel) projSel.value = pid;
        updateProjectButton(pid, label);
        closeAllPopovers(null);
        if (projForm) projForm.submit();
      });
    });
  })();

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

  function onPopoverDocClick(evt) {
    if (!evt.target.closest(".popover-wrap") && !evt.target.closest(".composer-popover")) {
      closeAllPopovers(null);
    }
    if (!evt.target.closest(".history-menu-wrap")) {
      document.querySelectorAll(".history-menu:not([hidden])").forEach(function (m) { m.hidden = true; });
      document.querySelectorAll("[data-conv-menu][aria-expanded='true']").forEach(function (b) { b.setAttribute("aria-expanded", "false"); });
    }
  }
  function onPopoverDocKey(evt) {
    if (evt.key === "Escape") closeAllPopovers(null);
  }
  document.addEventListener("click", onPopoverDocClick);
  document.addEventListener("touchstart", onPopoverDocClick, { passive: true });
  document.addEventListener("keydown", onPopoverDocKey);
  registerCleanup(function () {
    closeAllPopovers(null);
    document.removeEventListener("click", onPopoverDocClick);
    document.removeEventListener("touchstart", onPopoverDocClick);
    document.removeEventListener("keydown", onPopoverDocKey);
  });

  function shortModelLabel(id) {
    if (!id) return isRU() ? "Модель" : "Model";
    var parts = id.split("/");
    return parts.length > 1 ? parts[parts.length - 1] : id;
  }

  function buildModelBadge(meta, ru) {
    if (!meta) return null;
    if (meta.available === false) {
      var off = document.createElement("span");
      off.className = "model-badge model-badge-off";
      off.textContent = ru ? "Нет в /models" : "Unavailable";
      return off;
    }
    if (meta.is_free === true) {
      var fr = document.createElement("span");
      fr.className = "model-badge model-badge-free";
      fr.textContent = "Free";
      return fr;
    }
    if (meta.is_free === false) {
      var pd = document.createElement("span");
      pd.className = "model-badge model-badge-paid";
      pd.textContent = meta.prompt_price ? meta.prompt_price : "Paid";
      if (meta.prompt_price || meta.completion_price) {
        pd.title = (meta.prompt_price ? ("in: " + meta.prompt_price) : "") + (meta.completion_price ? (" · out: " + meta.completion_price) : "");
      }
      return pd;
    }
    return null;
  }

  function renderModelListItems(listEl, options, metaMap, curModel, query, freeOnly, onPick) {
    if (!listEl) return 0;
    var ru = isRU();
    var rawQ = (query || "").trim();
    var q = rawQ.toLowerCase();
    listEl.innerHTML = "";
    var shown = 0;
    var exactMatch = false;
    options.forEach(function (opt) {
      var val = typeof opt === "string" ? opt : opt.value;
      var text = typeof opt === "string" ? opt : (opt.textContent || opt.value);
      if (!val) return;
      if (rawQ && val.toLowerCase() === q) exactMatch = true;
      var meta = metaMap ? metaMap[val] : null;
      if (freeOnly && (!meta || meta.is_free !== true)) return;
      var metaName = meta && meta.name ? meta.name.toLowerCase() : "";
      if (q && val.toLowerCase().indexOf(q) === -1 && text.toLowerCase().indexOf(q) === -1 && metaName.indexOf(q) === -1) return;
      shown++;
      var item = document.createElement("button");
      item.type = "button";
      item.className = "model-opt" + (val === curModel ? " active" : "");
      item.setAttribute("role", "option");
      item.setAttribute("aria-selected", val === curModel ? "true" : "false");
      item.title = val + (meta && meta.context_length ? (" · ctx " + meta.context_length) : "");
      var lbl = document.createElement("span");
      lbl.className = "model-opt-label";
      lbl.textContent = text;
      item.appendChild(lbl);
      var rightWrap = document.createElement("span");
      rightWrap.className = "model-opt-right";
      var badge = buildModelBadge(meta, ru);
      if (badge) rightWrap.appendChild(badge);
      if (val === curModel) {
        var chk = document.createElement("span");
        chk.textContent = "✓";
        rightWrap.appendChild(chk);
      }
      item.appendChild(rightWrap);
      item.addEventListener("click", function () {
        if (onPick) onPick(val);
      });
      listEl.appendChild(item);
    });
    if (rawQ && !exactMatch) {
      var customItem = document.createElement("button");
      customItem.type = "button";
      customItem.className = "model-opt model-opt-custom";
      customItem.setAttribute("role", "option");
      customItem.textContent = (ru ? "+ Использовать модель «" : "+ Use model \"") + rawQ + (ru ? "»" : "\"");
      customItem.addEventListener("click", function () {
        if (onPick) onPick(rawQ);
      });
      listEl.appendChild(customItem);
    } else if (shown === 0) {
      var empty = document.createElement("div");
      empty.className = "muted text-xs";
      empty.style.padding = "0.45rem 0.6rem";
      empty.textContent = ru ? "Модели по фильтру не найдены." : "No matching models.";
      listEl.appendChild(empty);
    }
    return shown;
  }

  function ensurePopoverToolbar(popScope) {
    if (!popScope) return null;
    var head = popScope.querySelector(".model-popover-head");
    if (!head) return null;
    var bar = head.querySelector(".model-popover-tools");
    if (bar) return bar;
    var ru = isRU();
    bar = document.createElement("div");
    bar.className = "model-popover-tools";
    bar.innerHTML =
      '<div class="model-filter-group" role="group">' +
        '<button type="button" class="model-filter-btn active" data-model-filter="all">' + (ru ? "Все" : "All") + '</button>' +
        '<button type="button" class="model-filter-btn" data-model-filter="free">Free</button>' +
      '</div>' +
      '<button type="button" class="model-refresh-btn" title="' + (ru ? "Обновить список моделей" : "Refresh model catalog") + '">↻</button>';
    head.appendChild(bar);
    if (!head.querySelector(".model-popover-status")) {
      var st = document.createElement("div");
      st.className = "muted model-popover-status";
      st.hidden = true;
      head.appendChild(st);
    }
    bar.addEventListener("click", function (evt) { evt.stopPropagation(); });
    return bar;
  }

  window.akesRenderModelBrowser = function (container, opts) {
    if (!container || !opts || !opts.connId) return;
    var ru = isRU();
    var connId = opts.connId;
    var curModel = opts.currentModel || "";
    var chatOnly = !!opts.chatOnly;
    var freeOnly = false;
    var metaMap = {};
    var models = [];

    container.hidden = false;
    container.innerHTML =
      '<div class="model-browser-card">' +
        '<div class="model-popover-head">' +
          '<div class="model-browser-top">' +
            '<input type="search" class="input model-search" placeholder="' + (ru ? "Поиск модели…" : "Search models…") + '">' +
            '<div class="model-popover-tools">' +
              '<div class="model-filter-group" role="group">' +
                '<button type="button" class="model-filter-btn active" data-model-filter="all">' + (ru ? "Все" : "All") + '</button>' +
                '<button type="button" class="model-filter-btn" data-model-filter="free">Free</button>' +
              '</div>' +
              '<button type="button" class="model-refresh-btn" title="' + (ru ? "Обновить список с сервера провайдера" : "Refresh from provider") + '">↻</button>' +
            '</div>' +
          '</div>' +
          '<div class="muted text-xs model-browser-status"></div>' +
        '</div>' +
        '<div class="model-list" role="listbox"></div>' +
      '</div>';

    var searchEl = container.querySelector(".model-search");
    var listEl = container.querySelector(".model-list");
    var statusEl = container.querySelector(".model-browser-status");
    var refreshBtn = container.querySelector(".model-refresh-btn");
    var filterBtns = container.querySelectorAll("[data-model-filter]");

    function paint() {
      var shown = renderModelListItems(listEl, models, metaMap, curModel, searchEl.value, freeOnly, function (picked) {
        curModel = picked;
        paint();
        if (opts.onSelect) opts.onSelect(picked);
      });
      if (statusEl && models.length) {
        statusEl.textContent = (ru ? "Показано: " : "Showing: ") + shown + " / " + models.length;
      }
    }

    function load(forceRefresh) {
      if (refreshBtn) {
        refreshBtn.disabled = true;
        refreshBtn.classList.add("is-loading");
      }
      if (statusEl) statusEl.textContent = ru ? "Загрузка каталога /models…" : "Loading /models catalog…";
      var params = new URLSearchParams();
      if (chatOnly) params.set("chat", "1");
      if (forceRefresh) params.set("refresh", "1");
      else if (opts.preferCached) params.set("cached", "1");
      fetch("/api/providers/" + encodeURIComponent(connId) + "/models?" + params, { credentials: "same-origin" })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          models = (data && Array.isArray(data.models)) ? data.models : [];
          metaMap = {};
          if (data && Array.isArray(data.model_details)) {
            data.model_details.forEach(function (d) { if (d && d.id) metaMap[d.id] = d; });
          }
          if (!curModel && data && data.current) curModel = data.current;
          if (!models.length) {
            listEl.innerHTML = "";
            statusEl.textContent = data && data.error
              ? ((ru ? "Ошибка загрузки: " : "Load error: ") + data.error)
              : (ru ? "Провайдер вернул пустой список моделей." : "Provider returned no models.");
            return;
          }
          paint();
        })
        .catch(function (err) {
          if (statusEl) statusEl.textContent = (ru ? "Ошибка: " : "Error: ") + (err ? err.message : "failed");
        })
        .finally(function () {
          if (refreshBtn) {
            refreshBtn.disabled = false;
            refreshBtn.classList.remove("is-loading");
          }
        });
    }

    filterBtns.forEach(function (fb) {
      fb.addEventListener("click", function () {
        freeOnly = fb.getAttribute("data-model-filter") === "free";
        filterBtns.forEach(function (b) { b.classList.toggle("active", b === fb); });
        paint();
      });
    });
    if (searchEl) searchEl.addEventListener("input", paint);
    if (refreshBtn) refreshBtn.addEventListener("click", function () { load(true); });
    load(!!opts.forceRefresh);
  };

  function syncGeminiPickerUI(btn) {
    if (!btn) return;
    var ids = (btn.getAttribute("data-gemini-picker") || "").split("|");
    var connSel = document.getElementById(ids[0]);
    var modelSel = document.getElementById(ids[1]);
    if (!connSel || !modelSel) return;
    var nameEl = btn.querySelector(".gemini-model-name");
    var curModel = modelSel.value || "";
    var connOpt = connSel.options && connSel.selectedIndex >= 0 ? connSel.options[connSel.selectedIndex] : null;
    var connName = connOpt ? (connOpt.textContent || "").trim() : "";
    if (nameEl) nameEl.textContent = shortModelLabel(curModel);
    btn.title = curModel ? (connName ? connName + " · " + curModel : curModel) : (isRU() ? "Выбрать модель" : "Select model");

    var wrap = btn.closest(".popover-wrap");
    var popScope = btn._popoverEl || (wrap ? wrap.querySelector(".model-popover") : null);
    if (!popScope) return;
    var popConn = popScope.querySelector(".model-popover-conn");
    var listEl = popScope.querySelector(".model-list");
    var searchEl = popScope.querySelector(".model-search");
    var toolbar = ensurePopoverToolbar(popScope);
    if (popConn) {
      popConn.innerHTML = connSel.innerHTML;
      popConn.value = connSel.value;
    }
    if (toolbar && !toolbar.dataset.bound) {
      toolbar.dataset.bound = "1";
      toolbar.querySelectorAll("[data-model-filter]").forEach(function (fb) {
        fb.addEventListener("click", function () {
          popScope.dataset.freeOnly = fb.getAttribute("data-model-filter") === "free" ? "1" : "0";
          toolbar.querySelectorAll("[data-model-filter]").forEach(function (b) { b.classList.toggle("active", b === fb); });
          syncGeminiPickerUI(btn);
        });
      });
      var rBtn = toolbar.querySelector(".model-refresh-btn");
      if (rBtn) {
        rBtn.addEventListener("click", function () {
          if (connSel._refreshModels) {
            var ru = isRU();
            var popStatus = popScope.querySelector(".model-popover-status");
            rBtn.disabled = true;
            rBtn.classList.add("is-loading");
            rBtn.setAttribute("aria-busy", "true");
            if (popStatus) {
              popStatus.hidden = false;
              popStatus.textContent = ru ? "Обновляю список моделей…" : "Refreshing models…";
            }
            connSel._refreshModels(function (ok, count, errMsg) {
              rBtn.disabled = false;
              rBtn.classList.remove("is-loading");
              rBtn.removeAttribute("aria-busy");
              if (popStatus) {
                if (ok) {
                  popStatus.textContent = (ru ? "Обновлено: " : "Updated: ") + count;
                  setTimeout(function () { if (popStatus) popStatus.hidden = true; }, 2200);
                } else {
                  popStatus.textContent = (ru ? "Ошибка: " : "Error: ") + (errMsg || (ru ? "не удалось обновить" : "refresh failed"));
                }
              }
            });
          }
        });
      }
    }
    if (listEl) {
      var q = searchEl ? (searchEl.value || "") : "";
      var freeOnly = popScope.dataset.freeOnly === "1";
      var metaMap = modelSel._modelDetails || {};
      renderModelListItems(listEl, Array.from(modelSel.options), metaMap, curModel, q, freeOnly, function (pickedVal) {
        var hasOption = Array.from(modelSel.options).some(function (o) { return o.value === pickedVal; });
        if (!hasOption) {
          var customOpt = document.createElement("option");
          customOpt.value = pickedVal;
          customOpt.textContent = pickedVal;
          modelSel.appendChild(customOpt);
        }
        modelSel.value = pickedVal;
        modelSel.dispatchEvent(new Event("change", { bubbles: true }));
        syncGeminiPickerUI(btn);
        closeAllPopovers(null);
      });
    }
  }

  document.querySelectorAll("[data-gemini-picker]").forEach(function (btn) {
    var wrap = btn.closest(".popover-wrap");
    var pop = wrap ? wrap.querySelector(".model-popover") : null;
    if (pop) {
      btn._popoverEl = pop;
      pop._portalTrigger = btn;
    }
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
        positionTopbarPopover(btn, pop);
        if (searchEl && modelSel && modelSel.options.length > 0) {
          searchEl.hidden = false;
          searchEl.value = "";
          if (window.innerWidth > 820) {
            setTimeout(function () { searchEl.focus(); }, 20);
          }
        } else if (searchEl) {
          searchEl.hidden = true;
        }
        if (connSel && connSel.value && connSel._refreshModels && !connSel._refreshing && (!connSel._lastRefreshedAt || (Date.now() - connSel._lastRefreshedAt) > 300000)) {
          var rBtn = pop.querySelector(".model-refresh-btn");
          if (rBtn) rBtn.classList.add("is-loading");
          connSel._refreshModels(function () {
            if (rBtn) rBtn.classList.remove("is-loading");
          });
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

    function populateModels(connId, preferModel, thenSave, cached, forceRefresh, onDone) {
      if (!connId) { if (onDone) onDone(false, 0, ""); return; }
      var params = new URLSearchParams({ chat: "1" });
      if (cached) params.set("cached", "1");
      if (forceRefresh) params.set("refresh", "1");
      if (preferModel) params.set("selected", preferModel);
      var ok = false;
      var count = 0;
      var errMsg = "";
      connSel._refreshing = true;
      fetch("/api/providers/" + encodeURIComponent(connId) + "/models?" + params, { credentials: "same-origin" })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          var models = (data && data.models) ? data.models : [];
          if (connSel.value !== connId) return;
          if (cached && !forceRefresh && models.length <= 1) {
            connSel._refreshing = false;
            populateModels(connId, preferModel, thenSave, false, false, onDone);
            onDone = null;
            return;
          }
          if (data && data.error) errMsg = data.error;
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
          var metaMap = {};
          if (data && Array.isArray(data.model_details)) {
            data.model_details.forEach(function (d) { if (d && d.id) metaMap[d.id] = d; });
          }
          modelSel._modelDetails = metaMap;
          var target = preferModel || data.current || models[0];
          modelSel.innerHTML = "";
          models.forEach(function (m) {
            var opt = document.createElement("option");
            opt.value = m;
            opt.textContent = m;
            if (m === target) opt.selected = true;
            modelSel.appendChild(opt);
          });
          ok = !errMsg;
          count = models.length;
          if (forceRefresh && !errMsg) connSel._lastRefreshedAt = Date.now();
          syncGeminiPickerUI(geminiBtn);
          if (thenSave) persistModelChoice();
        })
        .catch(function (err) {
          errMsg = err && err.message ? err.message : "network error";
          if (thenSave && statusEl) {
            statusEl.textContent = "!";
            statusEl.hidden = false;
          }
        })
        .finally(function () {
          connSel._refreshing = false;
          if (onDone) onDone(ok, count, errMsg);
        });
    }

    connSel._refreshModels = function (doneCb) {
      populateModels(connSel.value, modelSel.value || connSel.getAttribute("data-active-model") || "", false, false, true, doneCb);
    };

    if (connSel.value && modelSel.options.length <= 1) {
      populateModels(connSel.value, connSel.getAttribute("data-active-model") || "", false, true, false);
    }
    connSel.addEventListener("change", function () {
      var opt = connSel.options[connSel.selectedIndex];
      var defModel = opt ? (opt.getAttribute("data-default-model") || "") : "";
      populateModels(connSel.value, defModel, autoSwitch, false, false);
    });
    if (autoSwitch) {
      modelSel.addEventListener("change", persistModelChoice);
      connSel._syncExternalSelection = function (nextConnId, nextModelId) {
        if (!nextConnId && !nextModelId) return;
        var curConn = connSel.value || "";
        var curModel = connSel.getAttribute("data-active-model") || modelSel.value || "";
        if (nextConnId && nextConnId !== curConn) {
          connSel.value = nextConnId;
          connSel.setAttribute("data-active-model", nextModelId || "");
          populateModels(nextConnId, nextModelId || "", false);
          return;
        }
        if (nextModelId && nextModelId !== curModel) {
          var hasOpt = Array.from(modelSel.options).some(function (o) { return o.value === nextModelId; });
          if (!hasOpt) {
            var opt = document.createElement("option");
            opt.value = nextModelId;
            opt.textContent = nextModelId;
            modelSel.appendChild(opt);
          }
          modelSel.value = nextModelId;
          connSel.setAttribute("data-active-model", nextModelId);
          syncGeminiPickerUI(geminiBtn);
        }
      };
    }
  }

  bindProviderModelPicker("akes-chat-conn", "akes-chat-model", true);
  bindProviderModelPicker("akes-welcome-conn", "akes-welcome-model", false);

  if (msgInput) {
    var prevInputLen = msgInput.value.length;
    var lastInputHeightPx = "";
    msgInput.addEventListener("input", function () {
      var curLen = msgInput.value.length;
      if (curLen < prevInputLen || !lastInputHeightPx) {
        msgInput.style.height = "auto";
      }
      prevInputLen = curLen;
      var nextPx = Math.min(msgInput.scrollHeight, 200) + "px";
      if (nextPx !== lastInputHeightPx) {
        msgInput.style.height = nextPx;
        lastInputHeightPx = nextPx;
      }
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
      if (!firstText && !(attHidden && attHidden.value)) return;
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
      if (typeof window.__akesUIFocus === "string" && window.__akesUIFocus) initBody.set("ui_focus", window.__akesUIFocus.slice(0, 2048));

      var draftText = msgInput ? msgInput.value : "";
      if (msgInput) {
        msgInput.value = "";
        msgInput.style.height = "auto";
        lastInputHeightPx = "";
      }
      var welcomeBox = document.querySelector(".chat-welcome");
      var optPreview = null;
      if (welcomeBox) {
        welcomeBox.querySelectorAll("h1, p").forEach(function (el) { el.style.display = "none"; });
        optPreview = document.createElement("div");
        optPreview.className = "chat-messages";
        optPreview.style.paddingBottom = "0.5rem";
        if (firstText) {
          var wUser = document.createElement("div");
          wUser.className = "msg msg-user";
          var wUBody = document.createElement("div");
          wUBody.className = "msg-body";
          wUBody.textContent = firstText;
          wUser.appendChild(wUBody);
          optPreview.appendChild(wUser);
        }
        var wAsst = document.createElement("div");
        wAsst.className = "msg msg-assistant";
        wAsst.innerHTML = '<div class="turn-status-pill is-active"><div class="turn-status-summary"><span class="turn-status-dot" aria-hidden="true"></span><span class="turn-status-text"></span></div></div>';
        wAsst.querySelector(".turn-status-text").textContent = isRU() ? "Создаю диалог…" : "Starting conversation…";
        optPreview.appendChild(wAsst);
        welcomeBox.insertBefore(optPreview, chatForm);
      }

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
          var nextUrl = "/?conv=" + encodeURIComponent(data.conversation_id);
          if (window.akesNavigate) {
            window.akesNavigate(nextUrl, { syncSidebar: true });
          } else {
            window.location.href = nextUrl;
          }
        } else if (window.akesNavigate) {
          window.akesNavigate("/", { syncSidebar: true });
        } else {
          window.location.reload();
        }
      }).catch(function (err) {
        if (optPreview && optPreview.parentNode) optPreview.remove();
        if (welcomeBox) welcomeBox.querySelectorAll("h1, p").forEach(function (el) { el.style.display = ""; });
        if (msgInput && draftText) msgInput.value = draftText;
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

    var runActive = !!((streamSource && streamSource.readyState !== 2) || activePostAbort || (stopBtn && !stopBtn.hidden));
    if (runActive) {
      if (!text || attIds) {
        uiToast(isRU() ? "Вложения можно отправить после завершения текущего ответа." : "Attachments can be sent after the current response finishes.", "warning");
        return;
      }
      if (queuedTurnText) {
        uiToast(isRU() ? "Уже есть одно сообщение в очереди; дождитесь его отправки." : "One message is already queued; wait for it to be sent.", "warning");
        return;
      }
      queuedTurnText = text;
      queuedTurnBubble = document.createElement("div");
      queuedTurnBubble.className = "msg msg-user msg-queued";
      queuedTurnBubble.setAttribute("data-role", "user");
      var queuedBody = document.createElement("div");
      queuedBody.className = "msg-body";
      queuedBody.textContent = text;
      var queuedLabel = document.createElement("div");
      queuedLabel.className = "queued-turn-label";
      queuedLabel.textContent = isRU() ? "Следующее сообщение · после текущего ответа" : "Next message · after current response";
      queuedTurnBubble.appendChild(queuedBody);
      queuedTurnBubble.appendChild(queuedLabel);
      msgList.appendChild(queuedTurnBubble);
      msgInput.value = "";
      msgInput.style.height = "auto";
      scrollMsgListIfPinned();
      uiToast(isRU() ? "Сообщение поставлено следующим после текущего ответа." : "Message queued after the current response.", "info");
      return;
    }

    // Append user bubble immediately (no "user" header)
    var uDiv = document.createElement("div");
    uDiv.className = "msg msg-user";
    uDiv.setAttribute("data-role", "user");
    uDiv.setAttribute("data-created-at", new Date().toISOString());
    if (pendingAttachments.length > 0) {
      var attsDiv = document.createElement("div");
      attsDiv.className = "msg-atts";
      pendingAttachments.forEach(function (att) {
        var lnk = document.createElement("a");
        lnk.href = "/attachments/" + encodeURIComponent(att.id);
        lnk.className = "msg-attachment" + (att.kind === "image" ? " msg-attachment-image" : "");
        lnk.title = (att.safe_name || "file") + " · " + (att.mime_type || att.kind || "file") + " · " + formatAttachmentSize(att.size_bytes);
        if (att.kind === "image") {
          lnk.target = "_blank";
          lnk.rel = "noopener";
          var im = document.createElement("img");
          im.src = "/attachments/" + encodeURIComponent(att.id);
          im.alt = att.safe_name || "image";
          im.className = "msg-att-img";
          lnk.appendChild(im);
        } else {
          var icon = document.createElement("span");
          icon.className = "attachment-file-icon";
          icon.setAttribute("aria-hidden", "true");
          icon.textContent = att.kind === "audio" ? "♫" : (att.kind === "video" ? "▶" : "▤");
          lnk.appendChild(icon);
        }
        var info = document.createElement("span");
        info.className = "attachment-info";
        var name = document.createElement("span");
        name.className = "attachment-name";
        name.textContent = att.safe_name || "file";
        info.appendChild(name);
        var meta = document.createElement("span");
        meta.className = "attachment-meta";
        meta.textContent = (att.mime_type || att.kind || "file") + " · " + formatAttachmentSize(att.size_bytes);
        info.appendChild(meta);
        lnk.appendChild(info);
        attsDiv.appendChild(lnk);
      });
      uDiv.appendChild(attsDiv);
    }
    var uBody = document.createElement("div");
    uBody.className = "msg-body";
    uBody.textContent = text;
    uDiv.appendChild(uBody);
    requestAnimationFrame(function () { applyUserMessageCollapse(uDiv); });
    var turnFrag = document.createDocumentFragment();
    turnFrag.appendChild(uDiv);

    var aDiv = document.createElement("div");
    aDiv.className = "msg msg-assistant";
    aDiv.setAttribute("data-role", "assistant");
    aDiv.dataset.liveTurn = "1";
    aDiv.setAttribute("data-created-at", new Date().toISOString());
    aDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
    aDiv.querySelector(".msg-role").textContent = activeModelLabel();
    var aBody = aDiv.querySelector(".msg-body");
    var pendingTyping = createTypingIndicator(isRU() ? "Отправка…" : "Sending…");
    pendingTyping.classList.add("typing-overlay");
    aDiv.insertBefore(pendingTyping, aBody);
    turnFrag.appendChild(aDiv);
    msgList.appendChild(turnFrag);
    resetMsgListPin();

    sendBtn.disabled = true;
    sendBtn.hidden = true;
    if (stopBtn) stopBtn.hidden = false;

    var body = new URLSearchParams();
    body.set("content", text);
    body.set("attachment_ids", attIds);
    body.set("async", "1");
    body.set("csrf_token", csrfToken());
    if (new URLSearchParams(window.location.search).get("diagnostics") === "1") body.set("diagnostics", "1");
    if (typeof window.__akesUIFocus === "string" && window.__akesUIFocus) body.set("ui_focus", window.__akesUIFocus.slice(0, 2048));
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
      if (r.status === 409) {
        return r.json().catch(function () { return {}; }).then(function (d) {
          var e = new Error((d && d.error) || "conversation_running");
          e.code = "conversation_running";
          throw e;
        });
      }
      if (!r.ok) return r.text().then(function (t) { throw new Error(t || ("HTTP " + r.status)); });
      if (pendingTyping && pendingTyping.parentNode) pendingTyping.parentNode.removeChild(pendingTyping);
      attachStream(aDiv, aBody, false, uDiv, reqStartedAt);
    }).catch(function (err) {
      activePostAbort = null;
      if (pendingTyping && pendingTyping.parentNode) pendingTyping.parentNode.removeChild(pendingTyping);
      if (streamSource) streamSource.close();
      if (err && err.code === "conversation_running") {
        if (aDiv && aDiv.parentNode) aDiv.parentNode.removeChild(aDiv);
        if (uDiv && uDiv.parentNode) uDiv.parentNode.removeChild(uDiv);
        if (msgInput && !msgInput.value) msgInput.value = text;
        uiToast(isRU() ? "Предыдущий ответ ещё выполняется. Нажмите «Стоп» или отправьте короткую корректировку." : "The previous response is still running. Press Stop or send a short steering note.", "warning");
      } else if (err && err.name === "AbortError") {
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
    resetMsgListPin();
  });

  // Cross-device / multi-tab real-time sync (sidebar conversations + active chat state & messages).
  // (Unread helpers live at outer-IIFE level, above the navigation shell.)
  var syncBusy = false;
  function syncCrossDevice() {
    if (syncBusy || document.visibilityState === "hidden" || navigator.onLine === false) return;
    refreshCurrentConvId();
    var liveStream = !!((streamSource && streamSource.readyState !== 2) || activePostAbort);
    syncBusy = true;
    // Always fetch conversation metadata so the sidebar updates during active streams/posting.
    // Skip message reconciliation while a live SSE stream or in-flight POST owns the current conversation.
    var url = "/api/sync" + (currentConvId ? ("?conv=" + encodeURIComponent(currentConvId)) : "");
    fetch(url, { headers: { "Accept": "application/json" }, credentials: "same-origin", cache: "no-store" })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (data) {
        if (!data) return;
        var sidebar = document.querySelector(".sidebar-history");
        if (sidebar && Array.isArray(data.conversations)) {
          var validConvIds = Object.create(null);
          data.conversations.forEach(function (c) {
            if (c && c.id) validConvIds[c.id] = true;
          });
          sidebar.querySelectorAll(".history-row[data-conv-row]").forEach(function (rowEl) {
            var rid = rowEl.getAttribute("data-conv-row");
            if (rid && !validConvIds[rid]) rowEl.remove();
          });
          pruneSeenConvUpdated(validConvIds);
          for (var i = data.conversations.length - 1; i >= 0; i--) {
            var c = data.conversations[i];
            if (!c || !c.id) continue;
            // Unread tracking: a background conv whose updated_at advanced is unread.
            loadSeenConvUpdated();
            if (c.id === currentConvId) {
              if (c.updated_at) { seenConvUpdated[c.id] = c.updated_at; }
              clearConvUnread(c.id);
            } else if (c.updated_at) {
              var prevSeen = seenConvUpdated[c.id] || "";
              if (!prevSeen) {
                // First sight: baseline, don't flag pre-existing convs as unread.
                seenConvUpdated[c.id] = c.updated_at;
              } else if (isConvNewer(c.updated_at, prevSeen)) {
                seenConvUpdated[c.id] = c.updated_at;
                saveSeenConvUpdated();
                var newRow = sidebar.querySelector('[data-conv-row="' + CSS.escape(c.id) + '"]');
                if (newRow && !newRow.classList.contains("has-unread")) {
                  notifyBackgroundReply(c.id, c.title);
                } else if (!newRow) {
                  // Row will be created below; flag it after insertion.
                  seenConvUpdated["__pending:" + c.id] = c.updated_at;
                }
              }
            }
            var existingRow = sidebar.querySelector('[data-conv-row="' + CSS.escape(c.id) + '"]');
            if (!existingRow) {
              var row = document.createElement("div");
              row.className = "history-row" + (c.id === currentConvId ? " active" : "") + (c.pinned ? " pinned" : "");
              row.setAttribute("data-conv-row", c.id);
              if (c.updated_at) row.setAttribute("data-conv-updated", c.updated_at);
              var dotEl = document.createElement("span");
              dotEl.className = "unread-dot";
              dotEl.setAttribute("aria-hidden", "true");
              dotEl.hidden = true;
              row.appendChild(dotEl);
              var lnk = document.createElement("a");
              lnk.className = "history-item";
              lnk.href = "/?conv=" + encodeURIComponent(c.id);
              lnk.title = c.title || "";
              if (c.pinned) {
                lnk.innerHTML = '<svg class="ico ico-xs history-pin-ico" aria-hidden="true"><use href="#ico-pin"/></svg><span class="history-item-title"></span>';
                lnk.querySelector(".history-item-title").textContent = c.title || "Новый диалог";
              } else {
                var tSpan = document.createElement("span");
                tSpan.className = "history-item-title";
                tSpan.textContent = c.title || "Новый диалог";
                lnk.appendChild(tSpan);
              }
              row.appendChild(lnk);
              if (c.id !== currentConvId && seenConvUpdated["__pending:" + c.id]) {
                delete seenConvUpdated["__pending:" + c.id];
                row.classList.add("has-unread");
                dotEl.hidden = false;
                updateChatsTabBadge();
                var ruP = typeof isRU === "function" && isRU();
                sendDesktopNotification(
                  ruP ? "AKES · новый ответ" : "AKES · new reply",
                  c.title || (ruP ? "В другом диалоге пришёл ответ." : "A reply arrived in another conversation."),
                  "akes-reply-" + c.id
                );
              }
              var firstNonPinned = sidebar.querySelector(".history-row:not(.pinned)");
              if (c.pinned || !firstNonPinned) {
                sidebar.insertBefore(row, sidebar.firstChild);
              } else {
                sidebar.insertBefore(row, firstNonPinned);
              }
            } else {
              existingRow.classList.toggle("pinned", Boolean(c.pinned));
              existingRow.classList.toggle("active", c.id === currentConvId);
              if (c.updated_at) existingRow.setAttribute("data-conv-updated", c.updated_at);
              if (c.id === currentConvId) {
                existingRow.classList.remove("has-unread");
                var selfDot = existingRow.querySelector(".unread-dot");
                if (selfDot) selfDot.hidden = true;
              }
              var linkEl = existingRow.querySelector(".history-item");
              if (linkEl && c.title) {
                linkEl.title = c.title;
                var titleSpan = linkEl.querySelector(".history-item-title");
                if (titleSpan) {
                  if (titleSpan.textContent !== c.title) titleSpan.textContent = c.title;
                } else if (linkEl.textContent.trim() !== c.title.trim()) {
                  linkEl.textContent = c.title;
                }
              }
            }
          }
          if (typeof window.akesRefreshHistoryModal === "function") {
            window.akesRefreshHistoryModal(data.conversations);
          }
        }
        if (convId && data.conversation) {
          var titleEl = document.querySelector(".chat-title");
          if (titleEl && data.conversation.title && titleEl.textContent !== data.conversation.title) {
            titleEl.textContent = data.conversation.title;
          }
          var projWrap = document.getElementById("akes-project-wrap");
          var projBtn = document.getElementById("akes-project-btn");
          var projSel = document.getElementById("akes-project-select");
          if (projWrap && projSel && typeof projWrap._syncProjectUI === "function" && (!projBtn || projBtn.getAttribute("aria-expanded") !== "true")) {
            var nextProjId = data.conversation.project_id || "";
            if ((projSel.value || "") !== nextProjId) {
              projSel.value = nextProjId;
              var optEl = projSel.options && projSel.selectedIndex >= 0 ? projSel.options[projSel.selectedIndex] : null;
              var nextProjLabel = nextProjId && optEl ? (optEl.textContent || "").trim() : "";
              projWrap._syncProjectUI(nextProjId, nextProjLabel);
            }
          }
          var chatConn = document.getElementById("akes-chat-conn");
          var chatModelBtn = document.getElementById("akes-chat-model-btn");
          if (chatConn && typeof chatConn._syncExternalSelection === "function" && (!chatModelBtn || chatModelBtn.getAttribute("aria-expanded") !== "true")) {
            chatConn._syncExternalSelection(data.active_connection_id || "", data.active_model_id || "");
          }
        }
        if (!liveStream && msgList && convId && Array.isArray(data.messages)) {
          var nearBottom = isMsgListNearBottom(120);
          var appended = false;
          // Cross-device deletions/edits: anything the server no longer
          // returns must leave the DOM (except live/optimistic bubbles that
          // have no server id yet).
          var serverMsgIds = Object.create(null);
          data.messages.forEach(function (sm) {
            if (sm && sm.id && (sm.role === "user" || sm.role === "assistant")) serverMsgIds[sm.id] = true;
          });
          msgList.querySelectorAll(".msg[data-msg-id]").forEach(function (el) {
            var mid = el.getAttribute("data-msg-id");
            if (!mid || serverMsgIds[mid]) return;
            if (el.dataset.liveTurn === "1" || el.dataset.interruptedLive === "1" || el.dataset.errorLive === "1") return;
            var wrapEl = el.parentNode && el.parentNode.classList && el.parentNode.classList.contains("msg-wrap") ? el.parentNode : el;
            wrapEl.remove();
            appended = true;
          });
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

            // 4. If message already exists in DOM, refresh its body when the
            // server copy changed underneath us (edit on another device).
            var existingMsg = msgList.querySelector('[data-msg-id="' + CSS.escape(m.id) + '"]');
            if (existingMsg) {
              var existingBody = existingMsg.querySelector(".msg-body");
              if (existingBody && !existingMsg.querySelector(".msg-edit-box")) {
                var plainServer = m.content.replace(/<think>[\s\S]*?<\/think>/gi, "").trim();
                var plainLocal = (existingBody.textContent || "").trim();
                if (plainServer !== plainLocal) {
                  if (m.role === "assistant") {
                    existingBody.innerHTML = m.content.trim() ? renderSafeMarkdown(m.content, m.id) : "";
                    existingBody.dataset.mdReady = "1";
                    foldHistoryThoughtsIntoPill(existingMsg, existingBody, null);
                  } else {
                    existingBody.textContent = m.content;
                  }
                  existingMsg.classList.remove("msg-collapsed", "msg-expanded");
                  var staleBtnSync = existingMsg.querySelector(":scope > .msg-expand-btn");
                  if (staleBtnSync) staleBtnSync.remove();
                  requestAnimationFrame(function () { applyUserMessageCollapse(existingMsg); });
                  appended = true;
                }
              }
              if (m.created_at && !existingMsg.hasAttribute("data-created-at")) {
                existingMsg.setAttribute("data-created-at", m.created_at);
                var roleElExisting = existingMsg.querySelector(".msg-role");
                if (roleElExisting && !roleElExisting.querySelector(".msg-time")) {
                  var timeSpanExisting = document.createElement("span");
                  timeSpanExisting.className = "msg-time mono tabular-nums";
                  timeSpanExisting.setAttribute("data-created-at", m.created_at);
                  timeSpanExisting.textContent = formatMsgTimestamp(m.created_at);
                  if (timeSpanExisting.textContent) roleElExisting.appendChild(document.createTextNode(" "));
                  roleElExisting.appendChild(timeSpanExisting);
                }
              }
              return;
            }

            // 5. If this is an assistant message and there is an active live turn, don't create a second bubble
            if (m.role === "assistant") {
              if (msgList.querySelector('[data-live-turn="1"]')) return;
              msgList.querySelectorAll('[data-interrupted-live="1"]').forEach(function (el) { el.remove(); });
              var unassignedA = msgList.querySelector('.msg-assistant:not([data-msg-id]):not([data-live-turn="1"])');
              if (unassignedA) {
                unassignedA.setAttribute("data-msg-id", m.id);
                appendMsgActions(unassignedA, "assistant", m.id, m.duration_ms || 0);
                return;
              }
            }

            var div = document.createElement("div");
            div.className = "msg " + (m.role === "user" ? "msg-user" : "msg-assistant");
            div.setAttribute("data-role", m.role);
            if (m.role === "assistant") {
              var roleEl = document.createElement("div");
              roleEl.className = "msg-role";
              roleEl.textContent = m.model_id || activeModelLabel();
              div.appendChild(roleEl);
            }
            if (m.created_at) div.setAttribute("data-created-at", m.created_at);
            var bodyEl = document.createElement("div");
            bodyEl.className = "msg-body";
            if (m.role === "assistant") {
              bodyEl.innerHTML = renderSafeMarkdown(m.content, m.id);
              bodyEl.dataset.mdReady = "1";
            } else {
              bodyEl.textContent = m.content;
            }
            div.appendChild(bodyEl);
            if (m.role !== "assistant") {
              requestAnimationFrame(function () { applyUserMessageCollapse(div); });
            }
            if (m.role === "assistant") {
              foldHistoryThoughtsIntoPill(div, bodyEl, null);
            }
            appendMsgActions(div, m.role, m.id, m.duration_ms || 0);
            msgList.appendChild(div);
            appended = true;
          });
          if (appended && nearBottom) {
            scrollChatToBottom();
          }
          if (data.running && (Date.now() - lastTurnFinishedAt > 3500) && (!streamSource || streamSource.readyState === 2) && !msgList.querySelector('[data-live-turn="1"]')) {
            msgList.querySelectorAll('[data-interrupted-live="1"]').forEach(function (el) { el.remove(); });
            var liveDiv = document.createElement("div");
            liveDiv.className = "msg msg-assistant";
            liveDiv.setAttribute("data-role", "assistant");
            liveDiv.dataset.liveTurn = "1";
            liveDiv.innerHTML = '<div class="msg-role"></div><div class="msg-body"></div>';
            liveDiv.querySelector(".msg-role").textContent = activeModelLabel();
            msgList.appendChild(liveDiv);
            sendBtn.disabled = true;
            sendBtn.hidden = true;
            if (stopBtn) stopBtn.hidden = false;
            attachStream(liveDiv, liveDiv.querySelector(".msg-body"), false);
            if (nearBottom) scrollChatToBottom(false);
          }
        }
      })
      .catch(function () {})
      .finally(function () { syncBusy = false; });
  }
  var syncTimer = setInterval(syncCrossDevice, 3000);
  function onChatVisChange() {
    if (document.visibilityState === "visible") syncCrossDevice();
  }
  function onChatWindowFocus() {
    syncCrossDevice();
  }
  function onChatOnline() {
    syncCrossDevice();
  }
  function onChatOffline() {
    uiToast(isRU() ? "Сеть отключена — синхронизация возобновится при подключении" : "Network offline — sync will resume when reconnected", "info");
  }
  function onChatConnectionChange() {
    if (navigator.onLine !== false) syncCrossDevice();
  }
  document.addEventListener("visibilitychange", onChatVisChange);
  window.addEventListener("focus", onChatWindowFocus);
  window.addEventListener("pageshow", onChatWindowFocus);
  window.addEventListener("online", onChatOnline);
  window.addEventListener("offline", onChatOffline);
  if (navigator.connection && typeof navigator.connection.addEventListener === "function") {
    navigator.connection.addEventListener("change", onChatConnectionChange);
  }
  registerCleanup(function () {
    clearInterval(syncTimer);
    document.removeEventListener("visibilitychange", onChatVisChange);
    window.removeEventListener("focus", onChatWindowFocus);
    window.removeEventListener("pageshow", onChatWindowFocus);
    window.removeEventListener("online", onChatOnline);
    window.removeEventListener("offline", onChatOffline);
    if (navigator.connection && typeof navigator.connection.removeEventListener === "function") {
      navigator.connection.removeEventListener("change", onChatConnectionChange);
    }
    if (streamSource) { try { streamSource.close(); } catch (_) {} streamSource = null; }
    if (activePostAbort) { try { activePostAbort.abort(); } catch (_) {} activePostAbort = null; }
  });
  } // end initChatSection

  // Local Decision Models Manager (Settings -> Models)
  function initLocalModelsManager() {
    var localModelList = document.querySelector("[data-local-model-list]");
    if (!localModelList) return;

    var ru = isRU();
    var localStatus = document.querySelector("[data-local-model-status]");
    var serviceBadge = document.querySelector("[data-local-service-badge]");
    var progressBox = document.querySelector("[data-local-model-progress]");
    var progressTitle = document.querySelector("[data-local-progress-title]");
    var progressMetrics = document.querySelector("[data-local-progress-metrics]");
    var progressBar = progressBox ? progressBox.querySelector(".lm-progress-bar") : null;
    var progressFill = document.querySelector("[data-local-progress-fill]");
    var progressSub = document.querySelector("[data-local-progress-sub]");
    var localImport = document.querySelector("[data-local-model-import]");
    var cancelDownload = document.querySelector("[data-local-model-cancel]");
    var runtimeList = document.querySelector("[data-local-runtime-list]");
    var refreshBtn = document.querySelector("[data-local-model-refresh]");
    var updatesBtn = document.querySelector("[data-local-model-updates]");
    var catalogBtn = document.querySelector("[data-local-model-catalog]");
    var importToggleBtn = document.querySelector("[data-local-model-import-toggle]");
    var disableBtn = document.querySelector("[data-local-model-disable]");
    var settingsForm = document.querySelector("[data-local-decision-settings]");

    var pendingModel = null;
    var progressTimer = null;
    var lastCatalog = [];

    function formatBytes(n) {
      var v = Number(n || 0);
      if (!Number.isFinite(v) || v <= 0) return ru ? "0 Б" : "0 B";
      var units = ru ? ["Б", "КБ", "МБ", "ГБ"] : ["B", "KB", "MB", "GB"];
      var idx = 0;
      while (v >= 1024 && idx < units.length - 1) {
        v /= 1024;
        idx++;
      }
      return (idx >= 2 ? v.toFixed(v >= 100 ? 0 : 1) : Math.round(v)) + " " + units[idx];
    }

    function specTotalSize(spec) {
      if (!spec || !Array.isArray(spec.Artifacts)) return 0;
      return spec.Artifacts.reduce(function (acc, a) { return acc + Number(a.size || a.Size || 0); }, 0);
    }

    function setBanner(msg, kind) {
      if (!localStatus) return;
      localStatus.textContent = msg || "";
      localStatus.classList.remove("is-error", "is-success");
      if (kind === "error") localStatus.classList.add("is-error");
      if (kind === "success") localStatus.classList.add("is-success");
    }

    function localPost(url, body, isForm) {
      return fetch(url, {
        method: "POST",
        credentials: "same-origin",
        headers: Object.assign({ "X-CSRF-Token": csrfToken() }, isForm ? {} : { "Content-Type": "application/json" }),
        body: body,
      });
    }

    function stageTitle(p) {
      var st = p.stage || p.status || "";
      if (st === "checking_resources") return ru ? "Проверка системных ресурсов (ОЗУ и диск)…" : "Checking system resources…";
      if (st === "python_runtime") return ru ? "Установка Python-окружения (torch, safetensors, tokenizers)…" : "Setting up Python runtime (torch, safetensors, tokenizers)…";
      if (st === "verifying") return ru ? "Проверка контрольных сумм и совместимости модели…" : "Verifying checksums and model compatibility…";
      if (st === "downloading") return ru ? "Скачивание файлов модели…" : "Downloading model artifacts…";
      if (st === "complete") return ru ? "Модель установлена и готова к активации" : "Model installed and ready";
      if (st === "cancelled") return ru ? "Загрузка отменена" : "Download cancelled";
      if (st === "failed") return ru ? "Ошибка загрузки или проверки" : "Download or verification failed";
      return ru ? "Подготовка…" : "Preparing…";
    }

    function hideProgressBox() {
      if (progressBox) progressBox.hidden = true;
      if (cancelDownload) cancelDownload.hidden = true;
      if (catalogBtn) catalogBtn.disabled = false;
    }

    function renderProgress(p) {
      if (!progressBox || !p || !p.status) return;
      progressBox.hidden = false;
      if (cancelDownload) cancelDownload.hidden = false;
      if (catalogBtn) catalogBtn.disabled = true;

      if (progressTitle) progressTitle.textContent = (p.id ? p.id + " · " : "") + stageTitle(p);

      var curGot = Number(p.all_bytes || p.bytes || 0);
      var curTotal = Number(p.all_total || p.total || 0);
      var hasPct = p.stage === "downloading" && curTotal > 0;
      var pct = hasPct ? Math.max(1, Math.min(100, Math.round((curGot / curTotal) * 100))) : 0;

      if (progressBar) {
        progressBar.classList.toggle("is-indeterminate", !hasPct);
      }
      if (progressFill) {
        progressFill.style.width = hasPct ? (pct + "%") : "40%";
      }
      if (progressMetrics) {
        if (hasPct) {
          progressMetrics.textContent = formatBytes(curGot) + " / " + formatBytes(curTotal) + " (" + pct + "%)";
        } else if (curGot > 0) {
          progressMetrics.textContent = formatBytes(curGot);
        } else {
          progressMetrics.textContent = ru ? "выполняется…" : "in progress…";
        }
      }
      if (progressSub) {
        var fileInfo = p.artifact || "";
        if (p.artifact_index && p.artifact_count) {
          fileInfo = (ru ? "Файл " : "File ") + p.artifact_index + "/" + p.artifact_count + ": " + fileInfo;
        }
        progressSub.textContent = fileInfo;
      }
      if (serviceBadge) {
        serviceBadge.textContent = ru ? ("Скачивание" + (hasPct ? " · " + pct + "%" : "…")) : ("Downloading" + (hasPct ? " · " + pct + "%" : "…"));
        serviceBadge.classList.remove("is-ready");
        serviceBadge.classList.add("is-downloading");
      }
    }

    function stopProgressPolling() {
      if (progressTimer) {
        clearInterval(progressTimer);
        progressTimer = null;
      }
    }

    function pollProgress(id, version) {
      pendingModel = { id: id, version: version };
      stopProgressPolling();
      function tick() {
        if (!pendingModel) return;
        fetch("/api/local-models/progress?id=" + encodeURIComponent(pendingModel.id) + "&version=" + encodeURIComponent(pendingModel.version), { credentials: "same-origin" })
          .then(function (r) { return r.ok ? r.json() : null; })
          .then(function (p) {
            if (!p || !p.status) return;
            if (p.status === "downloading" || p.status === "preparing") {
              renderProgress(p);
              return;
            }
            stopProgressPolling();
            hideProgressBox();
            var completedId = pendingModel ? pendingModel.id : id;
            pendingModel = null;
            if (p.status === "complete") {
              var okMsg = (ru ? "Модель установлена: " : "Model installed: ") + completedId;
              setBanner(okMsg, "success");
              uiToast(okMsg, "success");
              refreshLocalModels();
            } else if (p.status === "cancelled") {
              var canMsg = ru ? "Загрузка модели отменена." : "Model download cancelled.";
              setBanner(canMsg);
              uiToast(canMsg, "info");
              refreshLocalModels();
            } else if (p.status === "failed") {
              var errMsg = (ru ? "Ошибка установки: " : "Install failed: ") + (p.error || (ru ? "проверьте диагностику сервера" : "check server diagnostics"));
              setBanner(errMsg, "error");
              uiToast(errMsg, "error");
              refreshLocalModels();
            }
          })
          .catch(function () {});
      }
      tick();
      progressTimer = setInterval(tick, 650);
    }

    function startInstall(spec) {
      if (!spec || !spec.ID) return;
      if (pendingModel) {
        uiToast(ru ? "Уже идёт загрузка модели" : "A model download is already in progress", "info");
        return;
      }
      setBanner(ru ? ("Запуск загрузки " + spec.Name + "…") : ("Starting download of " + spec.Name + "…"));
      renderProgress({
        id: spec.ID,
        version: spec.Version,
        status: "downloading",
        stage: "checking_resources",
        artifact: spec.Name,
        all_total: specTotalSize(spec),
      });
      localPost("/api/local-models/install?async=1", JSON.stringify(spec))
        .then(function (r) {
          if (!r.ok) return r.text().then(function (t) { throw new Error(t || ("HTTP " + r.status)); });
          return r.json();
        })
        .then(function () {
          uiToast(ru ? ("Фоновая загрузка запущена: " + spec.Name) : ("Background download started: " + spec.Name), "info");
          pollProgress(spec.ID, spec.Version);
          refreshLocalModels();
        })
        .catch(function (err) {
          hideProgressBox();
          pendingModel = null;
          var msg = (ru ? "Не удалось начать загрузку: " : "Could not start download: ") + (err ? err.message : "error");
          setBanner(msg, "error");
          uiToast(msg, "error");
        });
    }

    function renderModelCards(data) {
      var installed = Array.isArray(data.models) ? data.models : [];
      var catalog = Array.isArray(data.catalog) && data.catalog.length ? data.catalog : lastCatalog;
      if (catalog.length) lastCatalog = catalog;
      var activeDownloads = Array.isArray(data.downloads) ? data.downloads : [];

      var installedMap = {};
      installed.forEach(function (m) { installedMap[m.ID + "@" + m.Version] = m; });
      var downloadMap = {};
      activeDownloads.forEach(function (d) { downloadMap[d.id + "@" + d.version] = d; });

      var activeModel = null;
      installed.forEach(function (m) { if (m.Active) activeModel = m; });

      if (serviceBadge) {
        serviceBadge.classList.remove("is-ready", "is-downloading");
        if (activeDownloads.length) {
          serviceBadge.textContent = ru ? "Скачивание…" : "Downloading…";
          serviceBadge.classList.add("is-downloading");
        } else if (data.decision_enabled && activeModel) {
          serviceBadge.textContent = (ru ? "● Активна: " : "● Active: ") + activeModel.Name;
          serviceBadge.classList.add("is-ready");
        } else if (data.decision_enabled) {
          serviceBadge.textContent = ru ? "● Готов" : "● Ready";
          serviceBadge.classList.add("is-ready");
        } else {
          serviceBadge.textContent = ru ? "○ Отключён" : "○ Disabled";
        }
      }
      if (disableBtn) {
        disableBtn.disabled = !data.decision_enabled;
      }

      if (activeDownloads.length && !pendingModel) {
        var d0 = activeDownloads[0];
        renderProgress(d0);
        pollProgress(d0.id, d0.version);
      }

      var merged = [];
      var seen = {};
      installed.forEach(function (m) {
        var key = m.ID + "@" + m.Version;
        seen[key] = true;
        merged.push({ kind: "installed", model: m, spec: null, dl: downloadMap[key] || null });
      });
      catalog.forEach(function (spec) {
        var key = spec.ID + "@" + spec.Version;
        if (!seen[key]) {
          seen[key] = true;
          merged.push({ kind: "catalog", model: null, spec: spec, dl: downloadMap[key] || null });
        }
      });

      localModelList.replaceChildren();
      if (!merged.length) {
        var emptyEl = document.createElement("div");
        emptyEl.className = "muted";
        emptyEl.textContent = ru ? "Нет доступных локальных моделей." : "No local models available.";
        localModelList.appendChild(emptyEl);
        return;
      }

      merged.forEach(function (entry) {
        var m = entry.model;
        var spec = entry.spec;
        var dl = entry.dl;
        var isInstalled = !!m;
        var isActive = !!(m && m.Active);
        var isDownloading = !!dl || (pendingModel && ((m && pendingModel.id === m.ID && pendingModel.version === m.Version) || (spec && pendingModel.id === spec.ID && pendingModel.version === spec.Version)));

        var card = document.createElement("div");
        card.className = "lm-model-card" + (isActive ? " is-active" : "");

        var info = document.createElement("div");
        info.className = "lm-model-info";

        var titleRow = document.createElement("div");
        titleRow.className = "lm-model-title-row";
        var nameSpan = document.createElement("span");
        nameSpan.className = "lm-model-name";
        nameSpan.textContent = isInstalled ? m.Name : spec.Name;
        titleRow.appendChild(nameSpan);

        var stBadge = document.createElement("span");
        if (isActive) {
          stBadge.className = "badge lm-badge-active";
          stBadge.textContent = ru ? "● Активна" : "● Active";
        } else if (isDownloading) {
          stBadge.className = "badge lm-badge-downloading";
          stBadge.textContent = ru ? "↓ Скачивается…" : "↓ Downloading…";
        } else if (isInstalled) {
          stBadge.className = "badge lm-badge-installed";
          stBadge.textContent = ru ? "✓ Скачана" : "✓ Downloaded";
        } else {
          stBadge.className = "badge lm-badge-missing";
          stBadge.textContent = ru ? "○ Не скачана" : "○ Not downloaded";
        }
        titleRow.appendChild(stBadge);

        var compatStatus = isInstalled ? (m.CompatibilityStatus || m.compatibility_status || "") : "";
        if (isInstalled && compatStatus) {
          var compat = document.createElement("span");
          compat.className = "badge " + (compatStatus === "compatible" ? "badge-ok" : "badge-warn");
          compat.textContent = compatStatus === "compatible"
            ? (ru ? "Совместима" : "Compatible")
            : compatStatus;
          titleRow.appendChild(compat);
        }

        info.appendChild(titleRow);

        var idStr = isInstalled ? m.ID : spec.ID;
        var verStr = isInstalled ? m.Version : spec.Version;
        var fmtStr = isInstalled ? m.Format : spec.Format;
        var sizeVal = isInstalled ? m.SizeBytes : specTotalSize(spec);
        var meta = document.createElement("div");
        meta.className = "lm-model-meta";
        meta.textContent = idStr + " · " + verStr + (fmtStr ? " · " + fmtStr : "") + (sizeVal > 0 ? " · " + formatBytes(sizeVal) : "");
        info.appendChild(meta);

        card.appendChild(info);

        var actions = document.createElement("div");
        actions.className = "lm-model-actions";

        if (isDownloading) {
          var cBtn = document.createElement("button");
          cBtn.type = "button";
          cBtn.className = "btn btn-danger btn-sm";
          cBtn.textContent = ru ? "Отменить" : "Cancel";
          cBtn.onclick = function () {
            localPost("/api/local-models/cancel", JSON.stringify({ id: idStr, version: verStr }))
              .then(function () { setBanner(ru ? "Отмена загрузки…" : "Cancelling download…"); })
              .catch(function () { uiToast(ru ? "Не удалось отменить" : "Cancel failed", "error"); });
          };
          actions.appendChild(cBtn);
        } else if (!isInstalled && spec) {
          var dlBtn = document.createElement("button");
          dlBtn.type = "button";
          dlBtn.className = "btn btn-primary btn-sm";
          dlBtn.textContent = ru ? "Скачать" : "Download";
          dlBtn.onclick = function () { startInstall(spec); };
          actions.appendChild(dlBtn);
        } else if (isInstalled) {
          var mCompat = m.CompatibilityStatus || m.compatibility_status || "";
          if (!isActive && mCompat === "compatible") {
            var actBtn = document.createElement("button");
            actBtn.type = "button";
            actBtn.className = "btn btn-primary btn-sm";
            actBtn.textContent = ru ? "Активировать" : "Activate";
            actBtn.onclick = function () {
              actBtn.disabled = true;
              setBanner(ru ? ("Активация " + m.Name + "…") : ("Activating " + m.Name + "…"));
              localPost("/api/local-models/activate", JSON.stringify({ id: m.ID, version: m.Version }))
                .then(function (r) { if (!r.ok) return r.text().then(function (t) { throw new Error(t); }); })
                .then(function () {
                  uiToast(ru ? ("Модель активирована: " + m.Name) : ("Activated: " + m.Name), "success");
                  setBanner(ru ? ("Активна модель: " + m.Name) : ("Active model: " + m.Name), "success");
                  refreshLocalModels();
                })
                .catch(function (err) {
                  actBtn.disabled = false;
                  var msg = (ru ? "Ошибка активации: " : "Activation failed: ") + (err ? err.message : "");
                  setBanner(msg, "error");
                  uiToast(msg, "error");
                });
            };
            actions.appendChild(actBtn);
          }
          if (isActive) {
            var offBtn = document.createElement("button");
            offBtn.type = "button";
            offBtn.className = "btn btn-sm";
            offBtn.textContent = ru ? "Отключить" : "Disable";
            offBtn.onclick = function () {
              localPost("/api/local-models/deactivate", "{}")
                .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); })
                .then(function () {
                  uiToast(ru ? "Сервис отключён" : "Service disabled", "info");
                  setBanner(ru ? "Decision Service отключён." : "Decision Service disabled.");
                  refreshLocalModels();
                })
                .catch(function () {
                  uiToast(ru ? "Не удалось отключить пока идут запросы" : "Cannot disable while requests are running", "error");
                });
            };
            actions.appendChild(offBtn);
          }
          if (!isActive) {
            var delBtn = document.createElement("button");
            delBtn.type = "button";
            delBtn.className = "btn btn-sm";
            delBtn.textContent = ru ? "Удалить" : "Delete";
            delBtn.onclick = function () {
              uiModal({
                mode: "confirm",
                title: ru ? "Удалить модель" : "Delete model",
                message: (ru ? "Удалить скачанную модель " : "Delete downloaded model ") + m.Name + "?",
                danger: true,
                okText: ru ? "Удалить" : "Delete",
              }).then(function (ok) {
                if (!ok) return;
                localPost("/api/local-models/delete", JSON.stringify({ id: m.ID, version: m.Version }))
                  .then(function (r) { if (!r.ok) return r.text().then(function (t) { throw new Error(t); }); })
                  .then(function () {
                    uiToast(ru ? "Модель удалена" : "Model deleted", "success");
                    setBanner(ru ? ("Модель удалена: " + m.Name) : ("Deleted: " + m.Name));
                    refreshLocalModels();
                  })
                  .catch(function (err) {
                    var msg = (ru ? "Ошибка удаления: " : "Delete failed: ") + (err ? err.message : "");
                    setBanner(msg, "error");
                    uiToast(msg, "error");
                  });
              });
            };
            actions.appendChild(delBtn);
          }
        }

        card.appendChild(actions);
        localModelList.appendChild(card);
      });
    }

    function refreshLocalModels(showToastOnDone) {
      if (refreshBtn) refreshBtn.disabled = true;
      fetch("/api/local-models", { credentials: "same-origin" })
        .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
        .then(function (data) {
          if (settingsForm) {
            settingsForm.elements.cpu_threads.value = data.cpu_threads || 2;
            settingsForm.elements.timeout_ms.value = data.timeout_ms || 750;
          }
          renderModelCards(data);
          if (runtimeList) {
            runtimeList.replaceChildren();
            (data.runtimes || []).forEach(function (runtime) {
              var row = document.createElement("div");
              row.className = "toolbar-row";
              row.style.cssText = "justify-content:space-between;gap:.4rem;padding:.25rem 0";
              var label = document.createElement("span");
              label.textContent = "ONNX Runtime " + runtime.version + " · " + runtime.platform + " · " + formatBytes(runtime.size_bytes);
              row.appendChild(label);
              var remove = document.createElement("button");
              remove.type = "button";
              remove.className = "btn btn-sm";
              remove.textContent = ru ? "Удалить" : "Remove";
              remove.onclick = function () {
                localPost("/api/local-models/runtimes/delete", JSON.stringify({ version: runtime.version, platform: runtime.platform }))
                  .then(function (r) { if (!r.ok) throw new Error(); refreshLocalModels(); })
                  .catch(function () {
                    var msg = ru ? "Runtime используется или не может быть удалён." : "Runtime is in use or could not be removed.";
                    setBanner(msg, "error");
                    uiToast(msg, "error");
                  });
              };
              row.appendChild(remove);
              runtimeList.appendChild(row);
            });
          }
          if (showToastOnDone) {
            uiToast(ru ? "Список моделей обновлён" : "Model list refreshed", "success");
          }
        })
        .catch(function (err) {
          setBanner((ru ? "Не удалось загрузить список моделей: " : "Local model manager unavailable: ") + (err ? err.message : ""), "error");
        })
        .finally(function () {
          if (refreshBtn) refreshBtn.disabled = false;
        });
    }

    if (refreshBtn) refreshBtn.addEventListener("click", function () { refreshLocalModels(true); });
    if (updatesBtn) {
      updatesBtn.addEventListener("click", function () {
        setBanner(ru ? "Проверка каталога моделей…" : "Checking built-in model catalog…");
        fetch("/api/local-models/updates", { credentials: "same-origin" })
          .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
          .then(function (data) {
            var updates = data.updates || [];
            var msg = updates.length
              ? (ru ? "Доступны для скачивания/обновления: " : "Available models/updates: ") + updates.map(function (m) { return m.Name + " (" + m.Version + ")"; }).join(", ")
              : (ru ? "Все модели из каталога уже скачаны и актуальны." : "All catalog models are installed and up to date.");
            setBanner(msg, "success");
            uiToast(msg, "info");
          })
          .catch(function () {
            var msg = ru ? "Не удалось проверить обновления." : "Could not check model updates.";
            setBanner(msg, "error");
            uiToast(msg, "error");
          });
      });
    }
    if (importToggleBtn && localImport) {
      importToggleBtn.addEventListener("click", function () { localImport.hidden = !localImport.hidden; });
    }
    if (disableBtn) {
      disableBtn.addEventListener("click", function () {
        localPost("/api/local-models/deactivate", "{}")
          .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); refreshLocalModels(); })
          .then(function () {
            var msg = ru ? "Сервис локальных моделей отключён." : "Local Decision Service disabled.";
            setBanner(msg);
            uiToast(msg, "info");
          })
          .catch(function () {
            var msg = ru ? "Невозможно отключить пока выполняются запросы." : "Could not deactivate while requests are running.";
            setBanner(msg, "error");
            uiToast(msg, "error");
          });
      });
    }
    if (cancelDownload) {
      cancelDownload.addEventListener("click", function () {
        if (!pendingModel) return;
        localPost("/api/local-models/cancel", JSON.stringify(pendingModel))
          .then(function () { setBanner(ru ? "Отмена загрузки модели…" : "Cancelling model download…"); })
          .catch(function () { uiToast(ru ? "Не удалось отменить загрузку" : "Could not cancel download", "error"); });
      });
    }
    if (catalogBtn) {
      catalogBtn.addEventListener("click", function () {
        setBanner(ru ? "Получение данных о модели Julia 2 INT8…" : "Fetching Julia 2 INT8 catalog entry…");
        fetch("/api/local-models/catalog", { credentials: "same-origin" })
          .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
          .then(function (specs) {
            if (!specs || !specs.length) throw new Error("Catalog is empty");
            startInstall(specs[0]);
          })
          .catch(function (err) {
            var msg = (ru ? "Ошибка каталога: " : "Catalog error: ") + (err ? err.message : "");
            setBanner(msg, "error");
            uiToast(msg, "error");
          });
      });
    }
    if (localImport) {
      localImport.addEventListener("submit", function (ev) {
        ev.preventDefault();
        var files = localImport.querySelector('[name="files"]').files;
        if (!files.length) return;
        var form = new FormData();
        var artifacts = [];
        Array.prototype.forEach.call(files, function (file) {
          artifacts.push({ Name: file.name, URL: "", SHA256: "", Size: file.size });
          form.append("files", file, file.name);
        });
        var spec = {
          ID: localImport.querySelector('[name="model_id"]').value,
          Name: "Imported decision model",
          Version: localImport.querySelector('[name="version"]').value,
          Revision: "local",
          Source: "local",
          Purpose: "decision",
          Runtime: "managed-python",
          Adapter: "julia2",
          Format: "safetensors",
          License: "",
          ContextWindow: 1024,
          Capabilities: ["choice", "score", "noul"],
          Artifacts: artifacts,
        };
        form.append("spec", JSON.stringify(spec));
        setBanner(ru ? "Импорт и проверка модели…" : "Validating and importing model…");
        localPost("/api/local-models/import", form, true)
          .then(function (r) { return r.text().then(function (t) { if (!r.ok) throw new Error(t); return t; }); })
          .then(function () {
            var msg = ru ? "Модель импортирована и проверена." : "Model imported and compatibility checked.";
            setBanner(msg, "success");
            uiToast(msg, "success");
            localImport.reset();
            localImport.hidden = true;
            refreshLocalModels();
          })
          .catch(function (e) {
            var msg = (e && e.message) ? e.message : (ru ? "Ошибка импорта." : "Import failed.");
            setBanner(msg, "error");
            uiToast(msg, "error");
          });
      });
    }
    if (settingsForm) {
      settingsForm.addEventListener("submit", function (ev) {
        ev.preventDefault();
        var form = ev.currentTarget;
        localPost("/api/local-models/settings", JSON.stringify({
          cpu_threads: Number(form.elements.cpu_threads.value),
          timeout_ms: Number(form.elements.timeout_ms.value),
        }))
          .then(function (r) {
            if (!r.ok) throw new Error(ru ? "Отключите сервис перед изменением параметров." : "Deactivate the service before changing runtime settings.");
            var msg = ru ? "Настройки ресурсов Decision Service сохранены." : "Decision Service resource settings saved.";
            setBanner(msg, "success");
            uiToast(msg, "success");
          })
          .catch(function (error) {
            setBanner(error.message, "error");
            uiToast(error.message, "error");
          });
      });
    }

    registerCleanup(stopProgressPolling);
    refreshLocalModels(false);
    initCloudflareDecision(ru);
  }

  function initCloudflareDecision(ru) {
    var root = document.getElementById("local-decision-models");
    if (!root) return;
    var badge = root.querySelector("[data-cf-status-badge]");
    var activeLabel = root.querySelector("[data-decision-active-label]");
    var fallbackLabel = root.querySelector("[data-decision-fallback-label]");
    var uiModeEl = root.querySelector("[data-decision-ui-mode]");
    var disabledNote = root.querySelector("[data-decision-disabled-note]");
    var localSection = root.querySelector("[data-decision-local-section]");
    var cloudSection = root.querySelector("[data-decision-cloud-section]");
    var advRoot = root.parentElement || document;
    var warnBox = root.querySelector("[data-cf-warning]");
    var errBox = root.querySelector("[data-cf-error]");
    var fbBox = root.querySelector("[data-cf-fallback]");
    var budgetMetrics = root.querySelector("[data-cf-budget-metrics]");
    var budgetFill = root.querySelector("[data-cf-budget-fill]");
    var budgetSub = root.querySelector("[data-cf-budget-sub]");
    var form = root.querySelector("[data-cf-form]");
    var accountEl = root.querySelector("[data-cf-account-id]");
    var tokenEl = root.querySelector("[data-cf-token]");
    var tokenHint = root.querySelector("[data-cf-token-hint]");
    var modelSelect = root.querySelector("[data-cf-model-select]");
    var customModelEl = advRoot.querySelector("[data-cf-custom-model]");
    var selectorEl = advRoot.querySelector("[data-cf-model-selector]");
    var ctxWindowEl = advRoot.querySelector("[data-cf-context-window]");
    var maxQEl = advRoot.querySelector("[data-cf-max-questions]");
    var neuronsInEl = advRoot.querySelector("[data-cf-neurons-in]");
    var limitPctEl = advRoot.querySelector("[data-cf-limit-pct]");
    var timeoutEl = advRoot.querySelector("[data-cf-timeout-ms]");
    var testBtn = root.querySelector("[data-cf-test]");
    var advSaveBtn = advRoot.querySelector("[data-cf-adv-save]");
    var refreshCatBtn = advRoot.querySelector("[data-cf-refresh-catalog]");
    var testResultEl = root.querySelector("[data-cf-test-result]");
    var curlBox = root.querySelector("[data-cf-curl-box]");
    var curlInput = root.querySelector("[data-cf-curl-input]");
    var curlBtn = root.querySelector("[data-cf-curl-import]");
    var curlStatus = root.querySelector("[data-cf-curl-status]");

    function applyModeVisibility(uiMode) {
      if (disabledNote) disabledNote.hidden = uiMode !== "disabled";
      if (localSection) localSection.hidden = !(uiMode === "local_only" || uiMode === "cloud_first");
      if (cloudSection) cloudSection.hidden = !(uiMode === "cloud_only" || uiMode === "cloud_first");
      if (badge) badge.hidden = !(uiMode === "cloud_only" || uiMode === "cloud_first");
    }

    function updateSummaryBar(data) {
      var rs = data.router_status || {};
      var localBadge = root.querySelector("[data-local-service-badge]");
      var localActive = !!(rs.local_available || (localBadge && localBadge.classList.contains("badge-ok")));
      var cfEnabled = !!data.enabled;
      var mode = data.mode || "local_only";

      var uiMode = "disabled";
      if (cfEnabled && mode === "cloud_first") uiMode = "cloud_first";
      else if (cfEnabled && mode === "cloud_only") uiMode = "cloud_only";
      else if (localActive) uiMode = "local_only";
      else if (cfEnabled) uiMode = "cloud_only";

      if (uiModeEl && !uiModeEl.dataset.userChanged) {
        uiModeEl.value = uiMode;
      }
      applyModeVisibility(uiModeEl ? uiModeEl.value : uiMode);

      if (activeLabel) {
        if (uiMode === "disabled") {
          activeLabel.textContent = ru ? "Отключено" : "Disabled";
        } else if (uiMode === "local_only") {
          activeLabel.textContent = ru ? "Локальная (Julia)" : "Local (Julia)";
        } else {
          activeLabel.textContent = "Cloudflare (" + (data.model_id || "@cf/cloudflare/clef-flash") + ")";
        }
      }
      if (fallbackLabel) {
        if (uiMode === "cloud_first") {
          fallbackLabel.textContent = localActive
            ? (ru ? "Локальная (Julia)" : "Local (Julia)")
            : (ru ? "Штатный fallback AKES (локальная не выбрана)" : "AKES default (no local model)");
        } else if (uiMode === "disabled") {
          fallbackLabel.textContent = ru ? "Штатный fallback AKES" : "AKES default";
        } else {
          fallbackLabel.textContent = ru ? "Штатный fallback AKES" : "AKES default";
        }
      }
    }

    function parseCurlCommand(raw) {
      var normalized = String(raw || "").replace(/\\\r?\n/g, " ");
      var tokens = [];
      var cur = "";
      var quote = null;
      for (var i = 0; i < normalized.length; i++) {
        var ch = normalized[i];
        if (quote) {
          if (ch === "\\" && quote === '"' && i + 1 < normalized.length) {
            cur += normalized[++i];
          } else if (ch === quote) {
            quote = null;
          } else {
            cur += ch;
          }
        } else if (ch === "'" || ch === '"') {
          quote = ch;
        } else if (/\s/.test(ch)) {
          if (cur !== "") {
            tokens.push(cur);
            cur = "";
          }
        } else {
          cur += ch;
        }
      }
      if (cur !== "") tokens.push(cur);

      var extracted = { account_id: "", api_token: "", model_id: "", model_selector: "" };
      for (var j = 0; j < tokens.length; j++) {
        var tok = tokens[j];
        var urlMatch = tok.match(/\/accounts\/([^\/\s?]+)\/ai\/run\/([^\s?]+)/);
        if (urlMatch) {
          extracted.account_id = decodeURIComponent(urlMatch[1]);
          extracted.model_id = decodeURIComponent(urlMatch[2]);
        }
        if ((tok === "-H" || tok === "--header") && j + 1 < tokens.length) {
          var hdr = tokens[++j];
          var authMatch = hdr.match(/^authorization\s*:\s*bearer\s+(.+)$/i);
          if (authMatch) extracted.api_token = authMatch[1].trim();
        } else if (/^authorization\s*:\s*bearer\s+/i.test(tok)) {
          extracted.api_token = tok.replace(/^authorization\s*:\s*bearer\s+/i, "").trim();
        }
        if ((tok === "-d" || tok === "--data" || tok === "--data-raw" || tok === "--data-binary") && j + 1 < tokens.length) {
          var bodyStr = tokens[++j];
          try {
            var parsed = JSON.parse(bodyStr);
            if (parsed && typeof parsed.model === "string" && parsed.model.trim() !== "") {
              extracted.model_selector = parsed.model.trim();
            }
          } catch (_) {}
        }
      }
      return extracted;
    }

    if (curlBtn && curlInput) {
      curlBtn.addEventListener("click", function () {
        var parsed = parseCurlCommand(curlInput.value);
        curlInput.value = "";
        var count = 0;
        if (parsed.account_id && accountEl) {
          accountEl.value = parsed.account_id;
          count++;
        }
        if (parsed.api_token && tokenEl) {
          tokenEl.value = parsed.api_token;
          count++;
        }
        if (parsed.model_id) {
          var matched = false;
          if (modelSelect) {
            for (var k = 0; k < modelSelect.options.length; k++) {
              if (modelSelect.options[k].value === parsed.model_id) {
                modelSelect.value = parsed.model_id;
                matched = true;
                break;
              }
            }
          }
          if (!matched && customModelEl) {
            customModelEl.value = parsed.model_id;
          }
          count++;
        }
        if (parsed.model_selector && selectorEl) {
          selectorEl.value = parsed.model_selector;
          count++;
        }
        if (curlStatus) {
          curlStatus.textContent = count > 0
            ? (ru ? "Параметры перенесены в форму (провайдер не активирован)." : "Fields populated (provider not activated).")
            : (ru ? "Не удалось извлечь параметры Cloudflare из cURL." : "Could not extract Cloudflare fields from cURL.");
        }
        if (count > 0 && curlBox) curlBox.open = false;
      });
    }

    function formatResetTimes(isoUTC) {
      if (!isoUTC) return "00:00 UTC";
      var d = new Date(isoUTC);
      if (isNaN(d.getTime())) return isoUTC;
      var utcStr = d.toISOString().slice(0, 16).replace("T", " ") + " UTC";
      var localStr = d.toLocaleString();
      return utcStr + " (" + (ru ? "локальное: " : "local: ") + localStr + ")";
    }

    function renderState(data) {
      var rs = data.router_status || {};
      var cs = rs.cloud || {};
      var state = cs.state || (data.enabled ? "not_configured" : "disabled");
      if (badge) {
        badge.textContent = state;
        badge.className = "badge " + (state === "ready" ? "badge-ok" : (state === "disabled" || state === "not_configured" ? "" : "badge-warn"));
      }
      if (errBox) {
        if (cs.last_error) {
          errBox.textContent = (ru ? "Последняя ошибка: " : "Last error: ") + cs.last_error;
          errBox.hidden = false;
        } else {
          errBox.hidden = true;
        }
      }
      if (fbBox) {
        if (rs.last_fallback_reason) {
          fbBox.textContent = (ru ? "Причина fallback: " : "Fallback reason: ") + rs.last_fallback_reason;
          fbBox.hidden = false;
        } else {
          fbBox.hidden = true;
        }
      }

      var b = data.budget_status || {};
      var used = Number(b.used_neurons || 0);
      var eff = Number(b.effective_budget_neurons || 8000);
      var rem = Number(b.remaining_neurons || 0);
      var pct = Number(b.usage_pct_of_effective || 0);
      var estTag = b.estimated_only ? (ru ? " · Estimated" : " · Estimated") : "";
      if (budgetMetrics) {
        budgetMetrics.textContent = used.toFixed(1) + " / " + eff.toFixed(0) + " Neurons (" + pct.toFixed(1) + "%)" + estTag;
      }
      if (budgetFill) {
        budgetFill.style.width = Math.min(100, Math.max(0, pct)) + "%";
      }
      if (budgetSub) {
        budgetSub.textContent = (ru ? "Остаток: " : "Remaining: ") + rem.toFixed(1) + " Neurons · " + (ru ? "Сброс: " : "Reset: ") + formatResetTimes(b.next_reset_utc);
      }
      if (warnBox) {
        if (b.budget_reached) {
          warnBox.textContent = (ru ? "Внутренний дневной бюджет исчерпан. Облачный провайдер временно приостановлен до " : "Daily internal budget reached. Cloud provider is temporarily suspended until ") + formatResetTimes(b.next_reset_utc) + ".";
          warnBox.hidden = false;
        } else if (b.warning_90_pct) {
          warnBox.textContent = (ru ? "Внимание: использовано ≥90% внутреннего дневного бюджета Cloudflare (" : "Warning: ≥90% of internal Cloudflare daily budget used (") + pct.toFixed(1) + "%).";
          warnBox.hidden = false;
        } else {
          warnBox.hidden = true;
        }
      }

      updateSummaryBar(data);
      if (accountEl) accountEl.value = data.account_id || "";
      if (tokenHint) tokenHint.textContent = data.has_token ? (ru ? "(сохранён зашифрованно)" : "(saved encrypted)") : "";
      if (limitPctEl && data.budget_policy) limitPctEl.value = data.budget_policy.usage_limit_pct || 80;
      if (timeoutEl && data.timeout_ms) timeoutEl.value = data.timeout_ms;

      if (modelSelect) {
        modelSelect.innerHTML = "";
        var catalog = data.catalog || [];
        var activeEntry = null;
        catalog.forEach(function (entry) {
          var opt = document.createElement("option");
          opt.value = entry.id;
          var label = entry.name || entry.id;
          if (entry.recommended) label += " (Recommended)";
          if (!entry.tariff_known) label += ru ? " [тариф не задан]" : " [tariff unknown]";
          opt.textContent = label;
          if (entry.id === data.model_id) {
            opt.selected = true;
            activeEntry = entry;
          }
          modelSelect.appendChild(opt);
        });
        if (activeEntry) {
          if (selectorEl) selectorEl.value = activeEntry.model_selector || "";
          if (ctxWindowEl) ctxWindowEl.value = activeEntry.context_window || 24576;
          if (maxQEl) maxQEl.value = activeEntry.max_questions || 64;
          if (neuronsInEl && activeEntry.pricing) neuronsInEl.value = activeEntry.pricing.neurons_per_1k_input || "";
        }
      }
    }

    function loadCloudflare() {
      fetch("/api/decision/cloudflare", { credentials: "same-origin" })
        .then(function (r) { if (!r.ok) throw new Error("load failed"); return r.json(); })
        .then(renderState)
        .catch(function () {});
    }

    function saveCloudflareSettings(enableCloud) {
      var customAdd = customModelEl ? customModelEl.value.trim() : "";
      var selectedModel = customAdd || (modelSelect ? modelSelect.value : "");
      var uiMode = uiModeEl ? uiModeEl.value : "cloud_first";
      var isCloudMode = uiMode === "cloud_only" || uiMode === "cloud_first";
      var payload = {
        enabled: enableCloud !== undefined ? enableCloud : isCloudMode,
        mode: uiMode === "cloud_only" ? "cloud_only" : (uiMode === "cloud_first" ? "cloud_first" : "local_only"),
        primary: isCloudMode ? "cloud" : "local",
        fallback: uiMode === "cloud_first" ? "local" : "none",
        account_id: accountEl ? accountEl.value.trim() : "",
        model_id: selectedModel,
        custom_model_add: customAdd,
        usage_limit_pct: limitPctEl ? Number(limitPctEl.value) : 80,
        timeout_ms: timeoutEl ? Number(timeoutEl.value) : 5000,
      };
      if (selectorEl && selectorEl.value.trim() !== "") {
        payload.model_selector = selectorEl.value.trim();
      }
      if (selectedModel && ((neuronsInEl && neuronsInEl.value !== "") || (ctxWindowEl && ctxWindowEl.value !== "") || (maxQEl && maxQEl.value !== ""))) {
        payload.tariff_update = {
          model_id: selectedModel,
          model_selector: selectorEl ? selectorEl.value.trim() : "",
          context_window: ctxWindowEl && ctxWindowEl.value ? Number(ctxWindowEl.value) : 24576,
          max_questions: maxQEl && maxQEl.value ? Number(maxQEl.value) : 64,
          neurons_per_1k_input: neuronsInEl && neuronsInEl.value ? Number(neuronsInEl.value) : 0,
        };
      }
      if (tokenEl && tokenEl.value.trim() !== "") {
        payload.api_token = tokenEl.value.trim();
      }
      return fetch("/api/decision/cloudflare/settings", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
        body: JSON.stringify(payload),
      })
        .then(function (r) { return r.text().then(function (t) { if (!r.ok) throw new Error(t); return JSON.parse(t); }); })
        .then(function (data) {
          if (tokenEl) tokenEl.value = "";
          if (customModelEl) customModelEl.value = "";
          if (uiModeEl) delete uiModeEl.dataset.userChanged;
          renderState(data);
          uiToast(ru ? "Настройки Decision Service сохранены." : "Decision Service settings saved.", "success");
        })
        .catch(function (err) {
          uiToast((err && err.message) || "Save failed", "error");
        });
    }

    if (uiModeEl) {
      uiModeEl.addEventListener("change", function () {
        uiModeEl.dataset.userChanged = "1";
        var next = uiModeEl.value;
        applyModeVisibility(next);
        if (next === "disabled") {
          fetch("/api/local-models/deactivate", {
            method: "POST",
            credentials: "same-origin",
            headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
            body: "{}",
          }).catch(function () {});
          saveCloudflareSettings(false);
        } else if (next === "local_only") {
          saveCloudflareSettings(false);
        }
      });
    }

    if (form) {
      form.addEventListener("submit", function (ev) {
        ev.preventDefault();
        saveCloudflareSettings(true);
      });
    }

    if (advSaveBtn) {
      advSaveBtn.addEventListener("click", function () {
        saveCloudflareSettings();
      });
    }

    if (testBtn) {
      testBtn.addEventListener("click", function () {
        if (testResultEl) testResultEl.textContent = ru ? "Проверка соединения…" : "Testing connection…";
        var payload = {
          account_id: accountEl ? accountEl.value.trim() : "",
          api_token: tokenEl ? tokenEl.value.trim() : "",
          model_id: (customModelEl && customModelEl.value.trim()) || (modelSelect ? modelSelect.value : ""),
        };
        fetch("/api/decision/cloudflare/test", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
          body: JSON.stringify(payload),
        })
          .then(function (r) { return r.json(); })
          .then(function (res) {
            if (res.ok) {
              var warnTariff = res.tariff_known === false
                ? (ru ? " · Внимание: не задан тариф (Neurons/1K), задайте его в Расширенных настройках перед использованием" : " · Warning: model tariff is not configured in Advanced settings")
                : "";
              if (testResultEl) testResultEl.textContent = (ru ? "Соединение успешно (" : "Connection OK (") + res.latency_ms + " ms)" + warnTariff;
              uiToast(res.tariff_known === false
                ? (ru ? "Cloudflare подключён, но задайте тариф модели." : "Cloudflare OK, please configure model tariff.")
                : (ru ? "Cloudflare подключён." : "Cloudflare connection OK."), res.tariff_known === false ? "info" : "success");
            } else {
              if (testResultEl) testResultEl.textContent = (ru ? "Ошибка (" : "Error (") + res.state + "): " + (res.error || "failed");
              uiToast(res.error || "Connection test failed", "error");
            }
          })
          .catch(function (err) {
            if (testResultEl) testResultEl.textContent = (err && err.message) || "Test failed";
          });
      });
    }

    if (refreshCatBtn) {
      refreshCatBtn.addEventListener("click", function () {
        fetch("/api/decision/cloudflare/catalog/refresh", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
          body: "{}",
        })
          .then(function (r) { return r.text().then(function (t) { if (!r.ok) throw new Error(t); return JSON.parse(t); }); })
          .then(function () {
            loadCloudflare();
            uiToast(ru ? "Каталог моделей обновлён (активная модель не изменена)." : "Catalog refreshed (active model unchanged).", "success");
          })
          .catch(function (err) {
            uiToast((err && err.message) || "Catalog refresh failed", "error");
          });
      });
    }

    loadCloudflare();
  }

  function initTaskEvidence() {
    document.querySelectorAll("[data-task-evidence]").forEach(function (form) {
      form.addEventListener("submit", function (event) {
        event.preventDefault();
        fetch("/tasks/" + encodeURIComponent(form.dataset.taskId) + "/evidence", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
          body: JSON.stringify({
            criterion_id: form.dataset.criterionId,
            artifact: form.elements.artifact.value,
            status: form.elements.status.value,
          }),
        })
          .then(function (response) {
            if (!response.ok) return response.text().then(function (message) { throw new Error(message); });
            if (window.akesNavigate) {
              window.akesNavigate(window.location.href, { replaceState: true });
            } else {
              location.reload();
            }
          })
          .catch(function (error) {
            var note = document.createElement("span");
            note.className = "muted";
            note.textContent = error.message || "Evidence could not be recorded";
            form.appendChild(note);
          });
      });
    });
  }

  function readDocAppVersion(doc) {
    var htmlEl = doc && doc.documentElement;
    var attrVer = htmlEl ? (htmlEl.getAttribute("data-app-version") || "").trim() : "";
    if (attrVer) return attrVer.replace(/^v/, "");
    var creditLink = doc ? doc.querySelector("[data-app-version-label], .brand-credit a:last-child") : null;
    var m = creditLink ? (creditLink.textContent || "").match(/AKES\s+v([^\s]+)/i) : null;
    return m ? m[1].trim() : "";
  }

  function syncRenderedAppVersion(ver) {
    var cleanVer = String(ver || "").replace(/^v/, "").trim();
    if (!cleanVer) return;
    var label = document.querySelector("[data-app-version-label]") || document.querySelector(".brand-credit a:last-child");
    if (label && (label.hasAttribute("data-app-version-label") || /^AKES\s+v/i.test(label.textContent.trim()))) {
      label.textContent = "AKES v" + cleanVer;
    }
    var curCode = document.querySelector("[data-version-current]");
    if (curCode) curCode.textContent = "v" + cleanVer;
  }

  function syncShellVersionOrReload(doc, targetUrl) {
    var liveVer = readDocAppVersion(document);
    var nextVer = readDocAppVersion(doc);
    if (liveVer && nextVer && liveVer !== nextVer) {
      window.location.href = targetUrl;
      return true;
    }
    if (nextVer) syncRenderedAppVersion(nextVer);
    return false;
  }

  // Cross-platform theme engine (dark / light / auto) + background PJAX single-window navigation
  var syncThemeUI = function () {};

  // Unread tracking for background conversations: last seen updated_at per conv,
  // persisted in localStorage. Shared by sync, sidebar, and the history modal.
  // (Level: outer IIFE — used both inside and outside the navigation shell below.)
  // updated_at arrives in mixed formats ("...T...Z" and SQLite "YYYY-MM-DD HH:MM:SS"),
  // so compare by parsed time, never by raw string.
  function parseConvTime(s) {
    if (!s) return 0;
    // SQLite "YYYY-MM-DD HH:MM:SS" is UTC — parse it as UTC explicitly.
    // A generic Date.parse would treat it as local time and shift it by the TZ offset.
    if (typeof s === "string" && s.length === 19 && s.charAt(10) === " ") {
      var u = Date.parse(s.replace(" ", "T") + "Z");
      if (!isNaN(u)) return u;
      return 0;
    }
    var t = Date.parse(s);
    return isNaN(t) ? 0 : t;
  }
  function isConvNewer(a, b) {
    return parseConvTime(a) > parseConvTime(b);
  }
  var seenConvUpdated = Object.create(null);
  var seenConvLoaded = false;
  function loadSeenConvUpdated() {
    if (seenConvLoaded) return seenConvUpdated;
    seenConvLoaded = true;
    try {
      var raw = window.localStorage.getItem("akes-seen-conv-updated");
      if (raw) {
        var parsed = JSON.parse(raw);
        if (parsed && typeof parsed === "object") seenConvUpdated = parsed;
      }
    } catch (_) {}
    return seenConvUpdated;
  }
  function saveSeenConvUpdated() {
    try { window.localStorage.setItem("akes-seen-conv-updated", JSON.stringify(seenConvUpdated)); } catch (_) {}
  }
  function clearConvUnread(id) {
    var row = id && document.querySelector('.sidebar-history [data-conv-row="' + CSS.escape(id) + '"]');
    if (row) {
      row.classList.remove("has-unread");
      var dot = row.querySelector(".unread-dot");
      if (dot) dot.hidden = true;
    }
    updateChatsTabBadge();
  }
  function setRowUnread(id, unread) {
    var row = id && document.querySelector('.sidebar-history [data-conv-row="' + CSS.escape(id) + '"]');
    if (!row) return;
    row.classList.toggle("has-unread", Boolean(unread));
    var dot = row.querySelector(".unread-dot");
    if (dot) dot.hidden = !unread;
  }
  function notifyBackgroundReply(id, title) {
    refreshCurrentConvId();
    if (!id || id === currentConvId) return;
    setRowUnread(id, true);
    updateChatsTabBadge();
    var ru = typeof isRU === "function" && isRU();
    sendDesktopNotification(
      ru ? "AKES · новый ответ" : "AKES · new reply",
      title || (ru ? "В другом диалоге пришёл ответ." : "A reply arrived in another conversation."),
      "akes-reply-" + id
    );
  }
  function updateChatsTabBadge() {
    var tab = document.getElementById("sidebar-chats-tab");
    if (!tab) return;
    var n = document.querySelectorAll(".sidebar-history .history-row.has-unread").length;
    var badge = tab.querySelector(".chats-tab-badge");
    if (n > 0) {
      if (!badge) {
        badge = document.createElement("span");
        badge.className = "chats-tab-badge";
        tab.appendChild(badge);
      }
      var label = n > 9 ? "9+" : String(n);
      badge.textContent = label;
      var ru = typeof isRU === "function" && isRU();
      tab.setAttribute("aria-label", (ru ? "Чаты, непрочитанных: " : "Chats, unread: ") + label);
      tab.classList.add("has-unread-count");
    } else {
      if (badge) badge.remove();
      tab.removeAttribute("aria-label");
      tab.classList.remove("has-unread-count");
    }
  }
  function pruneSeenConvUpdated(validIds) {
    loadSeenConvUpdated();
    var changed = false;
    Object.keys(seenConvUpdated).forEach(function (key) {
      if (key.indexOf("__pending:") === 0) return;
      if (!validIds[key]) { delete seenConvUpdated[key]; changed = true; }
    });
    if (changed) saveSeenConvUpdated();
  }
  function reapplyUnreadFromSeen() {
    loadSeenConvUpdated();
    refreshCurrentConvId();
    document.querySelectorAll(".sidebar-history .history-row[data-conv-row]").forEach(function (row) {
      var rid = row.getAttribute("data-conv-row");
      var upd = row.getAttribute("data-conv-updated") || "";
      var seen = (rid && seenConvUpdated[rid]) || "";
      var unread = Boolean(rid && rid !== currentConvId && upd && seen && isConvNewer(upd, seen));
      row.classList.toggle("has-unread", unread);
      var dot = row.querySelector(".unread-dot");
      if (dot) dot.hidden = !unread;
    });
    updateChatsTabBadge();
  }
  (function initThemeAndNavigationShell() {
    var mediaQuery = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;
    var root = document.documentElement;
    var navAbort = null;

    function normalizeThemeMode(m) {
      return (m === "light" || m === "dark" || m === "auto") ? m : "dark";
    }

    function resolveTheme(mode) {
      if (mode === "auto") {
        return (mediaQuery && mediaQuery.matches) ? "dark" : "light";
      }
      return mode;
    }

    function themeLabel(mode) {
      var ru = isRU();
      if (mode === "light") return ru ? "Светлая" : "Light";
      if (mode === "auto") return ru ? "Авто" : "Auto";
      return ru ? "Тёмная" : "Dark";
    }

    syncThemeUI = function () {
      var mode = normalizeThemeMode(root.getAttribute("data-theme-mode") || root.getAttribute("data-theme"));
      var nextMode = mode === "dark" ? "light" : (mode === "light" ? "auto" : "dark");
      var form = document.querySelector("[data-theme-form]");
      if (form) {
        var inp = form.querySelector('input[name="theme"]');
        if (inp) inp.value = nextMode;
      }
      document.querySelectorAll("[data-theme-toggle], [data-theme-quick]").forEach(function (btn) {
        btn.title = (isRU() ? "Тема: " : "Theme: ") + themeLabel(mode);
        btn.setAttribute("aria-label", (isRU() ? "Тема: " : "Theme: ") + themeLabel(mode));
      });
      document.querySelectorAll("[data-theme-select]").forEach(function (b) {
        var isCur = b.getAttribute("data-theme-select") === mode;
        b.classList.toggle("active", isCur);
        b.setAttribute("aria-pressed", isCur ? "true" : "false");
      });
    };

    function applyTheme(mode, persist) {
      mode = normalizeThemeMode(mode);
      var resolved = resolveTheme(mode);
      root.classList.add("theme-switching");
      setTimeout(function () { root.classList.remove("theme-switching"); }, 220);
      root.setAttribute("data-theme-mode", mode);
      root.setAttribute("data-theme", resolved);
      try { localStorage.setItem("akes_theme_mode", mode); } catch (_) {}
      var mc = document.querySelector('meta[name="theme-color"]');
      if (mc) mc.setAttribute("content", resolved === "dark" ? "#111416" : "#F9F9FC");
      var ma = document.querySelector('meta[name="apple-mobile-web-app-status-bar-style"]');
      if (ma) ma.setAttribute("content", resolved === "dark" ? "black" : "default");
      syncThemeUI();

      if (persist) {
        var fd = new URLSearchParams();
        fd.set("theme", mode);
        fd.set("csrf_token", csrfToken());
        fetch("/ui/theme", {
          method: "POST",
          credentials: "same-origin",
          headers: {
            "Accept": "application/json",
            "X-Requested-With": "akes-ajax",
            "X-CSRF-Token": csrfToken(),
            "Content-Type": "application/x-www-form-urlencoded",
          },
          body: fd.toString(),
        }).catch(function () {});
      }
    }

    if (mediaQuery) {
      var onMediaChange = function () {
        if (normalizeThemeMode(root.getAttribute("data-theme-mode")) === "auto") {
          applyTheme("auto", false);
        }
      };
      if (mediaQuery.addEventListener) {
        mediaQuery.addEventListener("change", onMediaChange);
      } else if (mediaQuery.addListener) {
        mediaQuery.addListener(onMediaChange);
      }
    }

    document.addEventListener("click", function (evt) {
      var quickBtn = evt.target.closest("[data-theme-quick]");
      if (quickBtn) {
        evt.preventDefault();
        var curMode = normalizeThemeMode(root.getAttribute("data-theme-mode") || root.getAttribute("data-theme"));
        var quickNext = curMode === "dark" ? "light" : (curMode === "light" ? "auto" : "dark");
        applyTheme(quickNext, true);
        uiToast((isRU() ? "Тема: " : "Theme: ") + themeLabel(quickNext), "info");
        return;
      }
      var selBtn = evt.target.closest("[data-theme-select]");
      if (selBtn) {
        evt.preventDefault();
        var chosen = selBtn.getAttribute("data-theme-select");
        applyTheme(chosen, true);
        uiToast((isRU() ? "Тема: " : "Theme: ") + themeLabel(chosen), "info");
      }
    });

    document.addEventListener("submit", function (evt) {
      var form = evt.target;
      if (!form || !form.matches) return;
      if (form.matches("[data-theme-form]")) {
        evt.preventDefault();
        var cur = normalizeThemeMode(root.getAttribute("data-theme-mode") || "dark");
        var next = cur === "dark" ? "light" : (cur === "light" ? "auto" : "dark");
        applyTheme(next, true);
        uiToast((isRU() ? "Тема: " : "Theme: ") + themeLabel(next), "info");
      }
    });

    function updateSidebarActiveState(targetUrl) {
      var u;
      try { u = new URL(targetUrl, window.location.origin); } catch (_) { return; }
      var path = u.pathname;
      var convParam = u.searchParams.get("conv") || "";

      document.querySelectorAll("#akes-sidebar .nav-link").forEach(function (lnk) {
        var href = lnk.getAttribute("href") || "";
        var active = false;
        if (href === "/") active = (path === "/");
        else if (href === "/settings") active = (path === "/settings" || path === "/admin" || path === "/onboarding" || path === "/about");
        else active = (path === href || path.indexOf(href + "/") === 0);
        lnk.classList.toggle("active", active);
        if (active) lnk.setAttribute("aria-current", "page"); else lnk.removeAttribute("aria-current");
      });
      var shell = document.querySelector(".app-shell");
      if (shell) {
        if (path === "/") shell.setAttribute("data-active-nav", "chat");
        else if (path.indexOf("/projects") === 0) shell.setAttribute("data-active-nav", "projects");
        else if (path.indexOf("/tasks") === 0) shell.setAttribute("data-active-nav", "tasks");
        else if (path.indexOf("/agents") === 0) shell.setAttribute("data-active-nav", "agents");
        else if (path.indexOf("/memory") === 0) shell.setAttribute("data-active-nav", "memory");
        else if (path.indexOf("/account") === 0) shell.setAttribute("data-active-nav", "account");
        else if (path.indexOf("/admin") === 0) shell.setAttribute("data-active-nav", "admin");
        else if (path.indexOf("/about") === 0) shell.setAttribute("data-active-nav", "about");
        else if (path.indexOf("/onboarding") === 0) shell.setAttribute("data-active-nav", "onboarding");
        else shell.setAttribute("data-active-nav", "settings");
      }

      document.querySelectorAll(".sidebar-history .history-row").forEach(function (row) {
        var rid = row.getAttribute("data-conv-row") || "";
        row.classList.toggle("active", path === "/" && !!convParam && rid === convParam);
        if (path === "/" && !!convParam && rid === convParam) {
          // Opening a conversation marks it seen.
          var upd = row.getAttribute("data-conv-updated") || "";
          loadSeenConvUpdated();
          if (upd) { seenConvUpdated[rid] = upd; saveSeenConvUpdated(); }
          row.classList.remove("has-unread");
          var d = row.querySelector(".unread-dot");
          if (d) d.hidden = true;
        }
      });
      updateChatsTabBadge();
    }

    function syncSidebarRowsFromDoc(doc, targetUrl) {
      var curBox = document.querySelector(".sidebar-history");
      var nextBox = doc.querySelector(".sidebar-history");
      if (!curBox || !nextBox) return;
      var savedScroll = curBox.scrollTop;
      var curRows = curBox.querySelectorAll(".history-row");
      var nextRows = nextBox.querySelectorAll(".history-row");
      // Check if IDs & order match exactly to avoid touching DOM unnecessarily
      var same = curRows.length === nextRows.length;
      if (same) {
        for (var i = 0; i < curRows.length; i++) {
          if (curRows[i].getAttribute("data-conv-row") !== nextRows[i].getAttribute("data-conv-row") ||
              curRows[i].classList.contains("pinned") !== nextRows[i].classList.contains("pinned")) {
            same = false;
            break;
          }
          var a1 = curRows[i].querySelector(".history-item");
          var a2 = nextRows[i].querySelector(".history-item");
          if (!a1 || !a2 || a1.textContent.trim() !== a2.textContent.trim()) {
            same = false;
            break;
          }
        }
      }
      if (!same) {
        curBox.innerHTML = nextBox.innerHTML;
        curBox.scrollTop = savedScroll;
      }
      updateSidebarActiveState(targetUrl);
      reapplyUnreadFromSeen();
    }

    function navigateTo(url, opts) {
      opts = opts || {};
      var target;
      try { target = new URL(url, window.location.origin); } catch (_) { window.location.href = url; return; }
      if (target.origin !== window.location.origin) { window.location.href = url; return; }

      if (navAbort) navAbort.abort();
      navAbort = new AbortController();

      var mainContent = document.querySelector(".main-area > main.content");
      if (!mainContent) { window.location.href = target.href; return; }

      fetch(target.href, {
        credentials: "same-origin",
        headers: { "X-Requested-With": "akes-pjax" },
        signal: navAbort.signal,
      })
        .then(function (resp) {
          if (resp.redirected && new URL(resp.url).pathname === "/login") {
            window.location.href = resp.url;
            return null;
          }
          var ct = (resp.headers.get("Content-Type") || "").toLowerCase();
          if (!resp.ok || ct.indexOf("text/html") === -1) {
            window.location.href = target.href;
            return null;
          }
          return resp.text().then(function (html) { return { html: html, finalUrl: resp.url || target.href }; });
        })
        .then(function (res) {
          if (!res) return;
          var parser = new DOMParser();
          var doc = parser.parseFromString(res.html, "text/html");
          var nextMain = doc.querySelector(".main-area > main.content");
          if (!nextMain) {
            window.location.href = res.finalUrl;
            return;
          }

          var finalWithHash = res.finalUrl;
          if (target.hash && finalWithHash.indexOf("#") === -1) finalWithHash += target.hash;
          if (syncShellVersionOrReload(doc, finalWithHash)) return;

          runPageCleanups();

          document.title = doc.title || document.title;
          var curCsrf = document.querySelector('meta[name="csrf-token"]');
          var nextCsrf = doc.querySelector('meta[name="csrf-token"]');
          if (curCsrf && nextCsrf) curCsrf.setAttribute("content", nextCsrf.getAttribute("content") || "");

          if (window.akesSyncShellRegions) window.akesSyncShellRegions(doc, finalWithHash);

          if (!opts.skipHistory) {
            if (opts.replaceState) {
              window.history.replaceState({ akesPjax: true }, "", finalWithHash);
            } else {
              window.history.pushState({ akesPjax: true }, "", finalWithHash);
            }
          }

          groupHistoryTools(nextMain);
          mainContent.innerHTML = nextMain.innerHTML;
          mainContent.classList.remove("is-entering");
          void mainContent.offsetWidth;
          mainContent.classList.add("is-entering");
          if (!document.getElementById("akes-messages")) {
            window.scrollTo(0, 0);
          }

          if (opts.syncSidebar) {
            syncSidebarRowsFromDoc(doc, finalWithHash);
          } else {
            updateSidebarActiveState(finalWithHash);
          }
          refreshCurrentConvId();

          if (doc.documentElement.lang) root.lang = doc.documentElement.lang;
          initPageModules();
          if (window.innerWidth <= 820) {
            if (window.akesCloseSidebar) window.akesCloseSidebar();
            if (window.akesCloseInspector) window.akesCloseInspector();
          }
        })
        .catch(function (err) {
          if (err && err.name === "AbortError") return;
          window.location.href = target.href;
        });
    }

    window.akesNavigate = navigateTo;

    function submitFormPjax(form, submitter) {
      var action = form.getAttribute("action") || window.location.pathname;
      var savedMainScroll = 0;
      var mainAreaEl = document.querySelector(".main-area");
      var savedWinY = window.scrollY || 0;
      if (mainAreaEl) savedMainScroll = mainAreaEl.scrollTop;
      var savedHash = window.location.hash || "";

      var busyBtn = submitter || form.querySelector('button[type="submit"], button:not([type])');
      if (busyBtn) {
        busyBtn.disabled = true;
        busyBtn.classList.add("is-busy");
      }

      var fd = new FormData(form);
      if (submitter && submitter.name) {
        fd.set(submitter.name, submitter.value || "");
      }
      var bodyParams = new URLSearchParams(fd);
      fetch(action, {
        method: "POST",
        credentials: "same-origin",
        headers: {
          "X-Requested-With": "akes-pjax",
          "X-CSRF-Token": csrfToken(),
          "Content-Type": "application/x-www-form-urlencoded",
        },
        body: bodyParams.toString(),
      }).then(function (resp) {
        if (resp.redirected && new URL(resp.url).pathname === "/login") {
          window.location.href = resp.url;
          return null;
        }
        var ct = (resp.headers.get("Content-Type") || "").toLowerCase();
        if (!resp.ok || ct.indexOf("text/html") === -1) {
          throw new Error("HTTP " + resp.status);
        }
        return resp.text().then(function (html) { return { html: html, finalUrl: resp.url || action }; });
      }).then(function (res) {
        if (!res) return;
        var parser = new DOMParser();
        var doc = parser.parseFromString(res.html, "text/html");
        var nextMain = doc.querySelector(".main-area > main.content");
        var mainContent = document.querySelector(".main-area > main.content");
        if (!nextMain || !mainContent) {
          window.location.href = res.finalUrl;
          return;
        }
        var finalObj = new URL(res.finalUrl, window.location.origin);
        if (!finalObj.hash && savedHash && finalObj.pathname === window.location.pathname) {
          finalObj.hash = savedHash;
        }
        if (syncShellVersionOrReload(doc, finalObj.href)) return;
        var openDetailsKeys = [];
        mainContent.querySelectorAll("details[open]").forEach(function (d) {
          var key = d.getAttribute("data-details-key") || d.id || "";
          if (key) openDetailsKeys.push(key);
        });
        runPageCleanups();
        document.title = doc.title || document.title;
        var curCsrf = document.querySelector('meta[name="csrf-token"]');
        var nextCsrf = doc.querySelector('meta[name="csrf-token"]');
        if (curCsrf && nextCsrf) curCsrf.setAttribute("content", nextCsrf.getAttribute("content") || "");

        if (window.history && window.history.replaceState) {
          window.history.replaceState({ akesPjax: true }, "", finalObj.href);
        }

        mainContent.innerHTML = nextMain.innerHTML;
        if (window.akesSyncShellRegions) window.akesSyncShellRegions(doc, finalObj.href);
        openDetailsKeys.forEach(function (key) {
          var match = mainContent.querySelector('details[data-details-key="' + CSS.escape(key) + '"]') || document.getElementById(key);
          if (match && match.tagName === "DETAILS") match.open = true;
        });
        var noticeEl = mainContent.querySelector(".alert-success");
        var errEl = mainContent.querySelector(".alert-error");
        if (errEl && errEl.textContent.trim()) {
          uiToast(errEl.textContent.trim(), "error");
        } else if (noticeEl && noticeEl.textContent.trim()) {
          uiToast(noticeEl.textContent.trim(), "success");
        }
        initPageModules();
        requestAnimationFrame(function () {
          if (mainAreaEl) mainAreaEl.scrollTop = savedMainScroll;
          window.scrollTo(0, savedWinY);
        });
      }).catch(function () {
        if (busyBtn) {
          busyBtn.disabled = false;
          busyBtn.classList.remove("is-busy");
        }
        if (!form.parentNode) document.body.appendChild(form);
        form.submit();
      });
    }
    window.akesSubmitForm = submitFormPjax;

    document.addEventListener("click", function (evt) {
      if (evt.defaultPrevented || evt.button !== 0 || evt.metaKey || evt.ctrlKey || evt.shiftKey || evt.altKey) return;
      var lnk = evt.target.closest("a[href]");
      if (!lnk) return;
      if (lnk.hasAttribute("download") || (lnk.getAttribute("target") && lnk.getAttribute("target") !== "_self")) return;
      var href = lnk.getAttribute("href") || "";
      if (!href || href.charAt(0) === "#" || href.indexOf("javascript:") === 0 || href.indexOf("mailto:") === 0) return;
      if (href.indexOf("/attachments/") === 0 || href.indexOf("/artifacts/") === 0 || href.indexOf("/api/") === 0) return;
      var url;
      try { url = new URL(lnk.href, window.location.origin); } catch (_) { return; }
      if (url.origin !== window.location.origin) return;
      if (url.pathname === window.location.pathname && url.search === window.location.search && url.hash) return;
      evt.preventDefault();
      navigateTo(url.href);
    });

    document.addEventListener("submit", function (evt) {
      var form = evt.target;
      if (!form || !form.getAttribute) return;
      var action = form.getAttribute("action") || "";

      // Background language toggle
      if (form.matches("[data-lang-form]")) {
        evt.preventDefault();
        var lBody = new URLSearchParams(new FormData(form));
        fetch("/ui/lang", {
          method: "POST",
          credentials: "same-origin",
          headers: {
            "Accept": "application/json",
            "X-Requested-With": "akes-ajax",
            "X-CSRF-Token": csrfToken(),
            "Content-Type": "application/x-www-form-urlencoded",
          },
          body: lBody.toString(),
        }).then(function (r) {
          if (!r.ok) throw new Error();
          window.location.reload();
        }).catch(function () { window.location.reload(); });
        return;
      }

      // Background Pin/Unpin conversation without losing scroll or interrupting chat
      if (/^\/conversations\/[^/]+\/pin$/.test(action)) {
        evt.preventDefault();
        var pBody = new URLSearchParams(new FormData(form));
        fetch(action, {
          method: "POST",
          credentials: "same-origin",
          headers: { "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
          body: pBody.toString(),
        }).then(function () {
          return fetch(window.location.href, { credentials: "same-origin", headers: { "X-Requested-With": "akes-pjax" } });
        }).then(function (r) { return r && r.ok ? r.text() : ""; })
          .then(function (html) {
            if (!html) return;
            var doc = new DOMParser().parseFromString(html, "text/html");
            if (syncShellVersionOrReload(doc, window.location.href)) return;
            syncSidebarRowsFromDoc(doc, window.location.href);
            uiToast(isRU() ? "Закрепление обновлено" : "Pin updated", "info");
          })
          .catch(function () { form.submit(); });
        return;
      }

      // Background Delete conversation after confirmation modal
      if (/^\/conversations\/[^/]+\/delete$/.test(action) && form.dataset.akesConfirmed === "1") {
        evt.preventDefault();
        var dBody = new URLSearchParams(new FormData(form));
        var delRow = form.closest(".history-row");
        var delCid = delRow ? delRow.getAttribute("data-conv-row") : "";
        var curConv = new URLSearchParams(window.location.search).get("conv") || "";
        fetch(action, {
          method: "POST",
          credentials: "same-origin",
          headers: { "X-CSRF-Token": csrfToken(), "Content-Type": "application/x-www-form-urlencoded" },
          body: dBody.toString(),
        }).then(function () {
          if (delRow) delRow.remove();
          uiToast(isRU() ? "Чат удалён" : "Chat deleted", "success");
          if (delCid && curConv === delCid) {
            navigateTo("/", { syncSidebar: true });
          }
        }).catch(function () { form.submit(); });
        return;
      }

      // Seamless PJAX POST for Settings / Providers / Projects / Tasks / Memory / Agents
      if ((form.method || "").toLowerCase() === "post" &&
          !form.hasAttribute("data-no-pjax") &&
          !form.querySelector('input[type="file"]') &&
          /^\/(providers|settings|memory|projects|tasks|agents)(\/|$)/.test(action) &&
          (!form.getAttribute("data-akes-confirm") || form.dataset.akesConfirmed === "1")) {
        evt.preventDefault();
        submitFormPjax(form, evt.submitter);
      }
    });

    window.addEventListener("popstate", function () {
      navigateTo(window.location.href, { skipHistory: true });
    });
  })();

  var lastVersionCheckPayload = null;
  var lastVersionCheckAt = 0;
  var activeUpdatePolling = false;
  var updateProgressTimer = null;
  var autoInitialRefreshTried = false;

  function setUpdatePopoverOpen(open) {
    var pop = document.getElementById("akes-update-popover");
    var pill = document.getElementById("akes-update-pill");
    if (!pop) return;
    pop.hidden = !open;
    if (pill) pill.setAttribute("aria-expanded", open ? "true" : "false");
  }

  function renderVersionCheckUI(data) {
    var ru = isRU();
    if (data && data.current_version) {
      var cleanServerVer = String(data.current_version).replace(/^v/, "").trim();
      if (cleanServerVer) {
        var pageVer = readDocAppVersion(document);
        syncRenderedAppVersion(cleanServerVer);
        var managedByDesktop = data && data.install_kind === "desktop_bundle";
        if (pageVer && pageVer !== cleanServerVer && !activeUpdatePolling && !managedByDesktop) {
          var chatInp = document.getElementById("chat-input");
          var hasDraft = Boolean(chatInp && chatInp.value && chatInp.value.trim());
          var streaming = Boolean(document.querySelector(".msg-streaming"));
          if (!hasDraft && !streaming) {
            window.location.reload();
            return;
          }
        }
      }
    }
    var prog = data && data.update_progress;
    var activeStages = { checking: true, downloading: true, verifying: true, waiting_idle: true, installing: true, restarting: true };
    var isActiveStage = Boolean(prog && activeStages[prog.stage]);
    var isProgErr = Boolean(prog && prog.stage === "error" && prog.message);
    var progLabel = (isActiveStage || isProgErr) ? formatUpdateProgressLabel(prog, ru) : "";
    var dlPct = (prog && prog.bytes_downloaded > 0 && prog.total_bytes > 0)
      ? Math.min(100, Math.round((prog.bytes_downloaded * 100) / prog.total_bytes))
      : 0;

    var corner = document.getElementById("akes-update-corner");
    var pill = document.getElementById("akes-update-pill");
    var showCorner = Boolean(isActiveStage || isProgErr || (data && data.update_available && data.latest_version));
    if (document.body) {
      document.body.classList.toggle("akes-has-update", showCorner);
    }
    if (corner) {
      corner.hidden = !showCorner;
    }
    if (pill && showCorner) {
      var stateKind = "available";
      if (prog && prog.stage === "restarting") {
        stateKind = "restarting";
      } else if (isActiveStage) {
        stateKind = dlPct > 0 ? "downloading" : "busy";
      } else if (isProgErr) {
        stateKind = "error";
      }
      pill.dataset.updState = stateKind;
      pill.style.setProperty("--akes-ring-pct", stateKind === "downloading" ? String(dlPct) : "0");
      if (progLabel) {
        pill.title = progLabel;
      } else if (data && data.latest_version) {
        pill.title = (ru ? "Доступно обновление AKES v" : "AKES update available: v") + data.latest_version;
      }
    } else if (!showCorner) {
      setUpdatePopoverOpen(false);
    }

    var pop = document.getElementById("akes-update-popover");
    if (pop && data) {
      var popVers = pop.querySelector("[data-upd-pop-versions]");
      var popBadge = pop.querySelector("[data-upd-pop-badge]");
      var popProgWrap = pop.querySelector("[data-upd-pop-progress-wrap]");
      var popBarFill = pop.querySelector("[data-upd-pop-bar-fill]");
      var popStage = pop.querySelector("[data-upd-pop-stage]");
      var popAuto = pop.querySelector("[data-upd-pop-auto]");
      var popApply = pop.querySelector("[data-upd-pop-apply]");
      var popRel = pop.querySelector("[data-upd-pop-release]");
      var targetVer = (prog && prog.target_version) || data.latest_version || "";
      var managedByDesktop = data.install_kind === "desktop_bundle";
      if (popVers) {
        var curStr = "v" + (data.current_version || readDocAppVersion(document));
        popVers.textContent = (targetVer && targetVer !== data.current_version) ? (curStr + " → v" + targetVer) : curStr;
      }
      if (popBadge) {
        if (prog && prog.stage === "restarting") {
          popBadge.textContent = ru ? "Перезапуск…" : "Restarting…";
          popBadge.className = "status-pill status-warning";
        } else if (isActiveStage) {
          popBadge.textContent = dlPct > 0 ? (dlPct + "%") : (ru ? "Обновление…" : "Updating…");
          popBadge.className = "status-pill status-info";
        } else if (isProgErr) {
          popBadge.textContent = ru ? "Ошибка" : "Error";
          popBadge.className = "status-pill status-error";
        } else if (managedByDesktop && data.update_available) {
          popBadge.textContent = ru ? "Через Desktop" : "Via Desktop";
          popBadge.className = "status-pill status-info";
        } else if (data.update_available) {
          popBadge.textContent = ru ? "Доступно" : "Available";
          popBadge.className = "status-pill status-warning";
        } else {
          popBadge.textContent = ru ? "Актуальная" : "Up to date";
          popBadge.className = "status-pill status-success";
        }
      }
      if (popProgWrap) {
        popProgWrap.hidden = !(isActiveStage || isProgErr);
      }
      if (popBarFill) {
        popBarFill.classList.toggle("indeterminate", isActiveStage && dlPct <= 0);
        popBarFill.style.width = isActiveStage ? (dlPct > 0 ? (dlPct + "%") : "38%") : (isProgErr ? "100%" : "0%");
      }
      if (popStage) {
        if (managedByDesktop && data.update_available && !isActiveStage && !isProgErr) {
          popStage.textContent = ru ? "Серверный core обновляется через AKES Desktop (Servers → Check Desktop Update…)." : "Server core is managed by AKES Desktop (Servers → Check Desktop Update…).";
        } else {
          popStage.textContent = progLabel;
        }
      }
      if (popAuto && typeof data.auto_update === "boolean") {
        popAuto.checked = Boolean(data.auto_update);
        popAuto.disabled = data.install_kind === "homebrew" || managedByDesktop;
      }
      if (popApply) {
        var canPopApply = Boolean(data.update_available && data.latest_version && data.can_self_update && !isActiveStage);
        popApply.hidden = !canPopApply;
        popApply.disabled = isActiveStage;
        if (canPopApply) {
          popApply.textContent = (ru ? "Обновить до v" : "Update to v") + data.latest_version;
        }
      }
      if (popRel) {
        if (data.release_url) {
          popRel.href = data.release_url;
          popRel.hidden = false;
        } else {
          popRel.hidden = true;
        }
      }
    }

    var statusEl = document.querySelector("[data-version-status]");
    var relLink = document.querySelector("[data-version-release-link]");
    var applyBtn = document.querySelector("[data-version-apply-btn]");
    var autoCb = document.querySelector("[data-version-auto-update]");
    var progressEl = document.querySelector("[data-version-progress]");
    var installEl = document.querySelector("[data-version-install-kind]");
    var cmdWrap = document.querySelector("[data-version-cmd-wrap]");
    if (autoCb && data && typeof data.auto_update === "boolean") {
      autoCb.checked = Boolean(data.auto_update);
      var autoSupported = data.install_kind !== "homebrew" && data.install_kind !== "desktop_bundle";
      autoCb.disabled = !autoSupported;
    }
    if (isActiveStage) {
      if (progressEl && progLabel) {
        progressEl.hidden = false;
        progressEl.className = "status-pill " + (prog.stage === "restarting" ? "status-warning" : "status-info") + " mt-sm";
        progressEl.textContent = progLabel;
      }
      if (prog.stage === "restarting" && prog.target_version && !activeUpdatePolling) {
        activeUpdatePolling = true;
        pollUntilUpdatedVersion(prog.target_version, progressEl, applyBtn, document.querySelector("[data-version-check-btn]"));
      } else if (prog.stage !== "restarting") {
        scheduleUpdateProgressPoll();
      }
    }
    if (statusEl && data) {
      var managedByDesktop = data.install_kind === "desktop_bundle";
      if (data.error && !data.latest_version) {
        statusEl.textContent = (ru ? "Ошибка проверки: " : "Check error: ") + data.error;
        statusEl.className = "ml-sm text-danger";
      } else if (managedByDesktop && data.update_available && data.latest_version) {
        statusEl.textContent = (ru ? "Доступна новая версия сервера: v" : "New server version available: v") + data.latest_version + (ru ? " (обновляется через AKES Desktop)" : " (managed by AKES Desktop)");
        statusEl.className = "ml-sm status-pill status-info";
      } else if (data.update_available && data.latest_version) {
        statusEl.textContent = (ru ? "Доступна новая версия: v" : "New version available: v") + data.latest_version;
        statusEl.className = "ml-sm status-pill status-warning";
      } else if (data.latest_version) {
        statusEl.textContent = (ru ? "Актуальная (v" : "Up to date (v") + data.latest_version + ")";
        statusEl.className = "ml-sm status-pill status-success";
      } else {
        statusEl.textContent = ru ? "Не проверялось" : "Not checked yet";
        statusEl.className = "ml-sm muted";
      }
    }
    if (applyBtn) {
      var canApply = Boolean(data && data.update_available && data.latest_version && data.can_self_update);
      applyBtn.hidden = !canApply;
      applyBtn.disabled = isActiveStage;
      if (canApply) {
        applyBtn.textContent = (ru ? "Скачать и обновить до v" : "Download & update to v") + data.latest_version;
      }
    }
    if (installEl && data && data.binary_path) {
      installEl.hidden = false;
      var modeLabel = data.install_kind === "homebrew"
        ? "Homebrew"
        : (data.install_kind === "desktop_bundle"
          ? (ru ? "Управляется AKES Desktop (.app)" : "Managed by AKES Desktop (.app)")
          : (data.can_self_update ? (ru ? "Прямое самообновление (SHA-256)" : "Direct self-update (SHA-256)") : (ru ? "Только чтение" : "Read-only")));
      installEl.textContent = modeLabel + " · " + data.binary_path;
      installEl.className = "muted text-xs mt-sm mono";
    }
    if (relLink) {
      if (data && data.release_url) {
        relLink.href = data.release_url;
        relLink.hidden = false;
      } else {
        relLink.hidden = true;
      }
    }
    if (cmdWrap) {
      var showCmd = Boolean(data && (data.install_kind === "homebrew" || (data.install_kind !== "desktop_bundle" && data.update_available && !data.can_self_update)));
      cmdWrap.hidden = !showCmd;
    }
  }

  function formatUpdateProgressLabel(prog, ru) {
    if (!prog) return "";
    var ver = prog.target_version ? ("v" + prog.target_version) : "";
    switch (prog.stage) {
      case "checking":
        return ru ? ("Проверяю релиз " + ver + "…") : ("Checking release " + ver + "…");
      case "downloading":
        if (prog.bytes_downloaded > 0 && prog.total_bytes > 0) {
          var mbDone = (prog.bytes_downloaded / (1024 * 1024)).toFixed(1);
          var mbTot = (prog.total_bytes / (1024 * 1024)).toFixed(1);
          var pct = Math.min(100, Math.round((prog.bytes_downloaded * 100) / prog.total_bytes));
          return (ru ? "Скачиваю " : "Downloading ") + ver + " (" + mbDone + "/" + mbTot + " MB · " + pct + "%)…";
        }
        return (ru ? "Скачиваю " : "Downloading ") + ver + "…";
      case "verifying":
        return (ru ? "Проверяю SHA-256 " : "Verifying SHA-256 ") + ver + "…";
      case "waiting_idle":
        return (ru ? "Ожидаю завершения активных задач перед перезапуском (" : "Waiting for active tasks before restarting (") + ver + ")…";
      case "installing":
        return (ru ? "Устанавливаю " : "Installing ") + ver + "…";
      case "restarting":
        return (ru ? "Перезапуск на " : "Restarting into ") + ver + (ru ? "… Ожидаю ответа сервера" : "… Waiting for server");
      default:
        return prog.message || "";
    }
  }

  function scheduleUpdateProgressPoll() {
    if (updateProgressTimer) return;
    updateProgressTimer = setTimeout(function () {
      updateProgressTimer = null;
      fetchVersionCheck(false, null, true);
    }, 450);
  }

  function fetchVersionCheck(forceRefresh, onDone, bypassClientCache) {
    if (!forceRefresh && !bypassClientCache && lastVersionCheckPayload) {
      renderVersionCheckUI(lastVersionCheckPayload);
      if (onDone) onDone(lastVersionCheckPayload);
      return;
    }
    var url = "/api/version/check" + (forceRefresh ? "?refresh=1" : "");
    fetch(url, { credentials: "same-origin", headers: { "Accept": "application/json" } })
      .then(function (r) {
        return r.json().catch(function () { return null; }).then(function (data) {
          if (r.ok) return data;
          return data || { error: "HTTP " + r.status };
        });
      })
      .then(function (data) {
        if (data) {
          lastVersionCheckAt = Date.now();
          lastVersionCheckPayload = data;
          renderVersionCheckUI(data);
          // Initial page load may see empty/stale server cache or a transient cached error.
          // Force one real refresh so the corner badge appears without opening settings.
          if (!forceRefresh && !data.latest_version && !autoInitialRefreshTried) {
            autoInitialRefreshTried = true;
            fetchVersionCheck(true, onDone, true);
            return;
          }
          // If a refresh still failed transiently, retry a couple times.
          if (forceRefresh && !data.latest_version && data.error && !window.__akesVersionRetryScheduled && (window.__akesVersionRetryCount || 0) < 2) {
            window.__akesVersionRetryScheduled = true;
            window.__akesVersionRetryCount = (window.__akesVersionRetryCount || 0) + 1;
            setTimeout(function () {
              window.__akesVersionRetryScheduled = false;
              fetchVersionCheck(true, null, true);
            }, 15000);
          }
          if (data.latest_version && !data.error) {
            window.__akesVersionRetryCount = 0;
          }
        }
        if (onDone) onDone(data);
      })
      .catch(function (err) {
        var data = { error: err && err.message ? err.message : "network_error", current_version: readDocAppVersion(document) };
        lastVersionCheckPayload = data;
        renderVersionCheckUI(data);
        if (forceRefresh && !window.__akesVersionRetryScheduled) {
          window.__akesVersionRetryScheduled = true;
          setTimeout(function () {
            window.__akesVersionRetryScheduled = false;
            autoInitialRefreshTried = false;
            fetchVersionCheck(true, null, true);
          }, 15000);
        }
        if (onDone) onDone(data);
      });
  }

  function pollUntilUpdatedVersion(targetVer, progressEl, applyBtn, checkBtn) {
    var ru = isRU();
    var attempts = 0;
    function tick() {
      attempts++;
      fetch("/healthz", { cache: "no-store" })
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (d) {
          if (d && d.status === "ok" && (d.version === targetVer || attempts >= 4)) {
            if (progressEl) {
              progressEl.textContent = (ru ? "Готово! Запущена версия v" : "Updated! Running v") + (d.version || targetVer);
              progressEl.className = "status-pill status-success mt-sm";
            }
            var popStage = document.querySelector("[data-upd-pop-stage]");
            if (popStage) popStage.textContent = (ru ? "Готово! Перезагружаю v" : "Ready! Reloading v") + (d.version || targetVer);
            uiToast((ru ? "AKES обновлён до v" : "AKES updated to v") + (d.version || targetVer), "success");
            setTimeout(function () { window.location.reload(); }, 600);
            return;
          }
          if (attempts < 45) setTimeout(tick, 700);
        })
        .catch(function () {
          if (attempts < 45) {
            setTimeout(tick, 700);
          } else {
            if (progressEl) {
              progressEl.textContent = ru ? "Сервер перезапускается — обновите страницу вручную через пару секунд." : "Server is restarting — reload the page in a few seconds.";
              progressEl.className = "status-pill status-warning mt-sm";
            }
            if (applyBtn) applyBtn.disabled = false;
            if (checkBtn) checkBtn.disabled = false;
          }
        });
    }
    setTimeout(tick, 900);
  }

  function setAutoUpdatePreference(nextVal, sourceEl) {
    var ru = isRU();
    var cbs = document.querySelectorAll("[data-version-auto-update], [data-upd-pop-auto]");
    cbs.forEach(function (cb) { cb.disabled = true; });
    return fetch("/api/version/auto-update", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Accept": "application/json", "Content-Type": "application/json", "X-CSRF-Token": csrfToken() },
      body: JSON.stringify({ enabled: Boolean(nextVal) })
    }).then(function (r) {
      return r.json().then(function (d) {
        if (!r.ok) throw new Error((d && d.error) || ("HTTP " + r.status));
        return d;
      });
    }).then(function (d) {
      var applied = Boolean(d && d.auto_update);
      cbs.forEach(function (cb) { cb.checked = applied; });
      if (lastVersionCheckPayload) lastVersionCheckPayload.auto_update = applied;
      if (d && d.check_started) fetchVersionCheck(false, null, true);
      uiToast(applied
        ? (d && d.check_started
          ? (ru ? "Автообновление включено — проверяю обновления сейчас" : "Auto-update enabled — checking for updates now")
          : (ru ? "Автообновление в фоне включено" : "Background auto-update enabled"))
        : (ru ? "Автообновление в фоне выключено" : "Background auto-update disabled"), "success");
    }).catch(function (err) {
      cbs.forEach(function (cb) { cb.checked = !nextVal; });
      if (sourceEl) sourceEl.checked = !nextVal;
      uiToast((ru ? "Ошибка сохранения: " : "Save failed: ") + (err ? err.message : "unknown"), "error");
    }).finally(function () {
      cbs.forEach(function (cb) { cb.disabled = false; });
    });
  }

  // System check button
  (function () {
    var btn = document.querySelector("[data-system-check-btn]");
    var result = document.querySelector("[data-system-check-result]");
    if (!btn) return;
    btn.addEventListener("click", function () {
      btn.disabled = true;
      if (result) result.textContent = isRU() ? "Проверяю..." : "Checking...";
      fetch("/api/system/check", { method: "POST", headers: { "X-Requested-With": "XMLHttpRequest" } })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          if (result) {
            var r = data.results || {};
            var lines = [];
            for (var k in r) {
              var v = r[k];
              lines.push(k + ": " + (v.status || JSON.stringify(v)));
            }
            result.textContent = lines.join(" | ");
          }
        })
        .catch(function (e) {
          if (result) result.textContent = (isRU() ? "Ошибка: " : "Error: ") + e.message;
        })
        .finally(function () { btn.disabled = false; });
    });
  })();
	
  function startInteractiveSelfUpdate() {
    var ru = isRU();
    var btn = document.querySelector("[data-version-check-btn]");
    var applyBtn = document.querySelector("[data-version-apply-btn]");
    var popApply = document.querySelector("[data-upd-pop-apply]");
    var progressEl = document.querySelector("[data-version-progress]");
    var ver = (lastVersionCheckPayload && lastVersionCheckPayload.latest_version) ? ("v" + lastVersionCheckPayload.latest_version) : "";
    var confirmFn = (window.akesUI && typeof window.akesUI.confirm === "function")
      ? window.akesUI.confirm.bind(window.akesUI)
      : function (opts) { return Promise.resolve(window.confirm((opts && (opts.message || opts.title)) || "")); };
    confirmFn({
      title: ru ? "Обновление AKES" : "Update AKES",
      message: ru ? ("Скачать " + ver + " с GitHub, проверить SHA-256 и перезапустить AKES?") : ("Download " + ver + " from GitHub, verify SHA-256, and restart AKES?"),
      okText: ru ? "Обновить" : "Update",
      danger: false
    }).then(function (ok) {
      if (!ok) return;
      if (applyBtn) { applyBtn.disabled = true; applyBtn.classList.add("is-busy"); }
      if (popApply) { popApply.disabled = true; popApply.classList.add("is-busy"); }
      if (btn) btn.disabled = true;
      setUpdatePopoverOpen(true);
      if (progressEl) {
        progressEl.hidden = false;
        progressEl.className = "status-pill status-info mt-sm";
        progressEl.textContent = ru ? "Проверяю релиз и скачиваю обновление…" : "Checking release and downloading update…";
      }
      scheduleUpdateProgressPoll();
      fetch("/api/version/update", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() }
      }).then(function (r) {
        return r.json().catch(function () { return null; }).then(function (d) {
          if (!r.ok) throw new Error((d && d.error) || ("HTTP " + r.status));
          if (!d) throw new Error("empty response");
          return d;
        });
      }).then(function (d) {
        if (d && d.status === "up_to_date") {
          if (applyBtn) { applyBtn.disabled = false; applyBtn.classList.remove("is-busy"); }
          if (popApply) { popApply.disabled = false; popApply.classList.remove("is-busy"); }
          if (btn) btn.disabled = false;
          if (progressEl) {
            progressEl.hidden = false;
            progressEl.className = "status-pill status-success mt-sm";
            progressEl.textContent = (ru ? "Уже установлена актуальная версия v" : "Already up to date: v") + d.current_version;
          }
          return;
        }
        if (d && d.status === "restarting") {
          if (progressEl) {
            progressEl.hidden = false;
            progressEl.className = "status-pill status-warning mt-sm";
            progressEl.textContent = (ru ? "Перезапуск на v" : "Restarting into v") + d.to_version + (ru ? "… Ожидаю ответа сервера" : "… Waiting for server");
          }
          uiToast((ru ? "Установлена v" : "Installed v") + d.to_version + (ru ? ", перезапуск…" : ", restarting…"), "info");
          pollUntilUpdatedVersion(d.to_version, progressEl, applyBtn, btn);
        }
      }).catch(function (err) {
        if (applyBtn) { applyBtn.disabled = false; applyBtn.classList.remove("is-busy"); }
        if (popApply) { popApply.disabled = false; popApply.classList.remove("is-busy"); }
        if (btn) btn.disabled = false;
        if (progressEl) {
          progressEl.hidden = false;
          progressEl.className = "status-pill status-error mt-sm";
          progressEl.textContent = (ru ? "Ошибка обновления: " : "Update error: ") + (err ? err.message : "unknown");
        }
        fetchVersionCheck(true, null, true);
        uiToast((ru ? "Ошибка обновления: " : "Update failed: ") + (err ? err.message : "unknown"), "error");
      });
    });
  }

  function initUpdateCornerPopover() {
    var corner = document.getElementById("akes-update-corner");
    var pill = document.getElementById("akes-update-pill");
    var pop = document.getElementById("akes-update-popover");
    if (!corner || !pill || !pop || corner.dataset.bound) return;
    corner.dataset.bound = "1";
    pill.addEventListener("click", function (e) {
      e.stopPropagation();
      var opening = pop.hidden;
      setUpdatePopoverOpen(opening);
      if (opening) fetchVersionCheck(false, null, true);
    });
    var closeBtn = pop.querySelector("[data-upd-pop-close]");
    if (closeBtn) closeBtn.addEventListener("click", function () { setUpdatePopoverOpen(false); });
    var settingsLink = pop.querySelector("[data-upd-pop-settings]");
    if (settingsLink) settingsLink.addEventListener("click", function () { setUpdatePopoverOpen(false); });
    var popAuto = pop.querySelector("[data-upd-pop-auto]");
    if (popAuto) popAuto.addEventListener("change", function () { setAutoUpdatePreference(popAuto.checked, popAuto); });
    var popApply = pop.querySelector("[data-upd-pop-apply]");
    if (popApply) popApply.addEventListener("click", function () { startInteractiveSelfUpdate(); });
    document.addEventListener("click", function (e) {
      if (!pop.hidden && !corner.contains(e.target)) setUpdatePopoverOpen(false);
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && !pop.hidden) setUpdatePopoverOpen(false);
    });
  }

  function initVersionUpdates() {
    initUpdateCornerPopover();
    var btn = document.querySelector("[data-version-check-btn]");
    var applyBtn = document.querySelector("[data-version-apply-btn]");
    var autoCb = document.querySelector("[data-version-auto-update]");
    fetchVersionCheck(false, null, true);
    if (autoCb && !autoCb.dataset.bound) {
      autoCb.dataset.bound = "1";
      autoCb.addEventListener("change", function () {
        setAutoUpdatePreference(autoCb.checked, autoCb);
      });
    }
    if (btn && !btn.dataset.bound) {
      btn.dataset.bound = "1";
      var ru = isRU();
      btn.addEventListener("click", function () {
        btn.disabled = true;
        btn.classList.add("is-busy");
        fetchVersionCheck(true, function (data) {
          btn.disabled = false;
          btn.classList.remove("is-busy");
          if (data && data.update_available && data.latest_version) {
            uiToast((ru ? "Доступна версия v" : "Update available: v") + data.latest_version, "info");
          } else if (data && data.latest_version) {
            uiToast((ru ? "У вас актуальная версия v" : "You are on the latest version v") + data.current_version, "success");
          }
        });
      });
    }
    if (applyBtn && !applyBtn.dataset.bound) {
      applyBtn.dataset.bound = "1";
      applyBtn.addEventListener("click", startInteractiveSelfUpdate);
    }
  }

  // Full conversation history modal ("Вся история" button in chat sidebar).
  function initHistoryModal() {
    var modal = document.getElementById("akes-history-modal");
    if (!modal || modal.dataset.bound) return;
    modal.dataset.bound = "1";
    var listEl = document.getElementById("akes-history-list");
    var searchEl = document.getElementById("akes-history-search");
    var statusEl = document.getElementById("akes-history-status");
    var allConvs = [];
    var lastFocus = null;

    function fmtDate(iso) {
      if (!iso) return "";
      var d = new Date(iso.length === 19 && iso[10] === " " ? iso.replace(" ", "T") + "Z" : iso);
      if (isNaN(d.getTime())) return String(iso).slice(0, 10);
      return d.toLocaleString(typeof isRU === "function" && isRU() ? "ru-RU" : undefined,
        { day: "2-digit", month: "2-digit", year: "numeric", hour: "2-digit", minute: "2-digit" });
    }
    function closeModal() {
      modal.hidden = true;
      modal.setAttribute("aria-hidden", "true");
      if (lastFocus && document.contains(lastFocus)) { try { lastFocus.focus(); } catch (_) {} }
      lastFocus = null;
    }
    function render(filter) {
      if (!listEl) return;
      listEl.innerHTML = "";
      var q = (filter || "").trim().toLowerCase();
      var shown = 0;
      allConvs.forEach(function (c) {
        var title = c.title || "";
        if (q && title.toLowerCase().indexOf(q) === -1) return;
        shown++;
        var a = document.createElement("a");
        a.className = "akes-history-row" + (c.id === refreshCurrentConvId() ? " active" : "");
        a.href = "/?conv=" + encodeURIComponent(c.id);
        a.setAttribute("role", "listitem");
        var dot = document.createElement("span");
        dot.className = "unread-dot";
        dot.setAttribute("aria-hidden", "true");
        dot.hidden = true;
        a.appendChild(dot);
        var body = document.createElement("span");
        body.className = "akes-history-body";
        var t = document.createElement("span");
        t.className = "akes-history-title";
        t.textContent = title || (typeof isRU === "function" && isRU() ? "Новый диалог" : "New chat");
        var meta = document.createElement("span");
        meta.className = "akes-history-meta mono";
        meta.textContent = fmtDate(c.updated_at);
        body.appendChild(t);
        body.appendChild(meta);
        a.appendChild(body);
        a.addEventListener("click", function (evt) {
          evt.preventDefault();
          closeModal();
          loadSeenConvUpdated();
          if (c.updated_at) { seenConvUpdated[c.id] = c.updated_at; saveSeenConvUpdated(); }
          clearConvUnread(c.id);
          if (typeof window.akesNavigate === "function") window.akesNavigate(a.href);
          else window.location.href = a.href;
        });
        listEl.appendChild(a);
      });
      if (statusEl) {
        var ru = typeof isRU === "function" && isRU();
        statusEl.textContent = shown === 0
          ? (ru ? "Ничего не найдено." : "Nothing found.")
          : (ru ? ("Диалогов: " + shown) : ("Conversations: " + shown));
      }
      // Reflect unread state from sidebar/seen map.
      loadSeenConvUpdated();
      Array.prototype.forEach.call(listEl.children, function (rowEl) {
        var href = rowEl.getAttribute("href") || "";
        var m = href.match(/[?&]conv=([^&]+)/);
        var id = m ? decodeURIComponent(m[1]) : "";
        var sideRow = id && document.querySelector('.sidebar-history [data-conv-row="' + CSS.escape(id) + '"]');
        var unread = Boolean(sideRow && sideRow.classList.contains("has-unread"));
        rowEl.classList.toggle("has-unread", unread);
        var d = rowEl.querySelector(".unread-dot");
        if (d) d.hidden = !unread;
      });
    }
    function openModal() {
      lastFocus = document.activeElement;
      modal.hidden = false;
      modal.setAttribute("aria-hidden", "false");
      if (searchEl) searchEl.value = "";
      if (statusEl) statusEl.textContent = typeof isRU === "function" && isRU() ? "Загрузка…" : "Loading…";
      if (listEl) listEl.innerHTML = "";
      fetch("/api/conversations?limit=500", { headers: { "Accept": "application/json" }, credentials: "same-origin", cache: "no-store" })
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (data) {
          allConvs = (data && Array.isArray(data.conversations)) ? data.conversations : [];
          render("");
        })
        .catch(function () {
          allConvs = [];
          render("");
        });
      if (searchEl) setTimeout(function () { try { searchEl.focus(); } catch (_) {} }, 50);
    }
    document.addEventListener("click", function (evt) {
      if (evt.target.closest("[data-history-open]")) { evt.preventDefault(); openModal(); return; }
      if (evt.target.closest("[data-history-close]") || evt.target === modal) closeModal();
    });
    if (searchEl) searchEl.addEventListener("input", function () { render(searchEl.value); });
    document.addEventListener("keydown", function (evt) {
      if (evt.key === "Escape" && !modal.hidden) closeModal();
    });
    // Live-refresh hook: syncCrossDevice calls it so an open modal picks up
    // new/renamed conversations without reopening.
    window.akesRefreshHistoryModal = function (convs) {
      if (modal.hidden || !Array.isArray(convs)) return;
      allConvs = convs;
      render(searchEl ? searchEl.value : "");
    };
  }

  function initPageModules() {
    groupHistoryTools();
    initSettingsTabs();
    initHistoryModal();
    initProviderSettingsHelpers();
    initProjectDirBrowser();
    initChatSection();
    initLocalModelsManager();
    initTaskEvidence();
    initDesktopNotificationsUI();
    initVersionUpdates();
    if (window.akesRefreshRuntimeStatus) window.akesRefreshRuntimeStatus();
    syncThemeUI();
  }

  initPageModules();
  reapplyUnreadFromSeen();
  setInterval(function () { fetchVersionCheck(false, null, true); }, 15 * 60 * 1000);
  window.addEventListener("focus", function () {
    if (Date.now() - lastVersionCheckAt > 45 * 1000) fetchVersionCheck(false, null, true);
  });
})();

/* ===================== Projects: native GitHub integration ===================== */
(function () {
  "use strict";

  function ghFetch(method, url, body) {
    var opts = { method: method, credentials: "same-origin", headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() } };
    if (body !== undefined && body !== null) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    return fetch(url, opts).then(function (r) {
      return r.text().then(function (t) {
        var data = null;
        try { data = t ? JSON.parse(t) : null; } catch (_) {}
        if (!r.ok) {
          var msg = (data && data.error) || t || (r.status + " " + r.statusText);
          throw new Error(msg);
        }
        return data;
      });
    });
  }

  function ru() { return isRU(); }
  function esc(s) {
    var d = document.createElement("div");
    d.textContent = s == null ? "" : String(s);
    return d.innerHTML;
  }

  /* ---- Device flow connect ---- */
  window.akesGitHubDeviceFlow = function (btn) {
    var panel = document.getElementById("akes-gh-device-flow");
    if (!panel) return;
    panel.hidden = false;
    if (btn) btn.disabled = true;
    var statusEl = document.getElementById("akes-gh-flow-status");
    ghFetch("POST", "/api/github/device/start").then(function (dc) {
      var codeEl = document.getElementById("akes-gh-user-code");
      if (codeEl) codeEl.textContent = dc.user_code;
      if (statusEl) statusEl.textContent = ru() ? "Ожидание авторизации…" : "Waiting for authorization…";
      pollDevice(dc.device_code, dc.interval || 5, dc.expires_in || 900, statusEl, btn);
    }).catch(function (e) {
      if (statusEl) statusEl.textContent = (ru() ? "Ошибка: " : "Error: ") + e.message;
      if (btn) btn.disabled = false;
      window.akesUI.toast(e.message, "error");
    });
  };

  function pollDevice(deviceCode, intervalSec, expiresInSeconds, statusEl, btn) {
    var deadline = Date.now() + expiresInSeconds * 1000;
    var interval = intervalSec;
    function tick() {
      if (Date.now() > deadline) {
        if (statusEl) statusEl.textContent = ru() ? "Код истёк. Повторите попытку." : "Code expired. Try again.";
        if (btn) btn.disabled = false;
        return;
      }
      ghFetch("POST", "/api/github/device/poll", { device_code: deviceCode }).then(function (res) {
        if (res && res.status === "pending") {
          setTimeout(tick, interval * 1000);
          return;
        }
        if (statusEl) statusEl.textContent = ru() ? "Аккаунт подключён. Обновление страницы…" : "Account connected. Reloading…";
        setTimeout(function () { window.location.reload(); }, 900);
      }).catch(function (e) {
        if (statusEl) statusEl.textContent = (ru() ? "Ошибка: " : "Error: ") + e.message;
        if (btn) btn.disabled = false;
      });
    }
    setTimeout(tick, interval * 1000);
  }

  window.akesGitHubReauth = function (id) {
    ghFetch("POST", "/api/github/accounts/" + encodeURIComponent(id) + "/reauth").then(function () {
      window.akesGitHubDeviceFlow(null);
    }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
  };

  /* ---- Repository browser ---- */
  var ghPage = 1;
  window.akesGitHubLoadRepos = function (page) {
    var list = document.getElementById("akes-gh-repo-list");
    if (!list) return;
    if (page) { ghPage = page; list.innerHTML = ""; }
    var vis = (document.getElementById("akes-gh-visibility") || {}).value || "all";
    var more = document.getElementById("akes-gh-more");
    ghFetch("GET", "/api/github/repositories?page=" + ghPage + "&per_page=30&visibility=" + encodeURIComponent(vis)).then(function (res) {
      var repos = (res && res.repositories) || [];
      repos.forEach(function (repo) { list.appendChild(repoCard(repo)); });
      if (more) more.hidden = repos.length < 30;
      ghPage += 1;
      if (!repos.length && ghPage === 2) {
        list.innerHTML = '<p class="muted text-sm">' + (ru() ? "Репозитории не найдены." : "No repositories found.") + "</p>";
      }
    }).catch(function (e) {
      list.innerHTML = '<p class="muted text-sm">' + esc(e.message) + "</p>";
    });
  };

  function repoCard(repo) {
    var card = document.createElement("div");
    card.className = "row-between gap-sm row-wrap border-bottom pb-sm";
    var left = document.createElement("div");
    left.className = "min-w-0 row-wrap gap-xs";
    left.innerHTML =
      '<strong>' + esc(repo.full_name || repo.name) + "</strong>" +
      (repo.private ? '<span class="meta-chip mono text-xs">private</span>' : '<span class="meta-chip mono text-xs">public</span>') +
      (repo.default_branch ? '<span class="meta-chip mono text-xs">' + esc(repo.default_branch) + "</span>" : "") +
      (repo.description ? '<span class="muted text-xs">' + esc(repo.description) + "</span>" : "");
    var right = document.createElement("div");
    right.className = "toolbar-row gap-xs";
    var cloneBtn = document.createElement("button");
    cloneBtn.type = "button";
    cloneBtn.className = "btn btn-primary btn-sm";
    cloneBtn.textContent = ru() ? "Склонировать" : "Clone";
    cloneBtn.addEventListener("click", function () {
      window.akesUI.prompt({
        title: ru() ? "Склонировать " + (repo.full_name || repo.name) : "Clone " + (repo.full_name || repo.name),
        message: ru() ? "Локальный путь (пусто = папка по умолчанию):" : "Local path (empty = default folder):",
        value: "",
        okText: ru() ? "Склонировать" : "Clone",
      }).then(function (path) {
        if (path === null) return;
        cloneBtn.disabled = true;
        ghFetch("POST", "/api/projects/clone", { owner_repo: repo.full_name, local_path: path }).then(function () {
          window.akesUI.toast(ru() ? "Склонировано." : "Cloned.", "success");
          setTimeout(function () { window.location.href = "/projects?view=local"; }, 700);
        }).catch(function (e) {
          cloneBtn.disabled = false;
          window.akesUI.toast(e.message, "error");
        });
      });
    });
    right.appendChild(cloneBtn);
    card.appendChild(left);
    card.appendChild(right);
    return card;
  }

  var visSel = document.getElementById("akes-gh-visibility");
  if (visSel) visSel.addEventListener("change", function () { window.akesGitHubLoadRepos(1); });

  /* ---- Local project actions ---- */
  var cloneForm = document.querySelector("[data-gh-clone-form]");
  if (cloneForm) {
    cloneForm.addEventListener("submit", function (evt) {
      evt.preventDefault();
      var fd = new FormData(cloneForm);
      cloneForm.querySelector("button").disabled = true;
      ghFetch("POST", "/api/projects/clone", { owner_repo: fd.get("owner_repo"), local_path: fd.get("local_path") }).then(function () {
        window.akesUI.toast(ru() ? "Склонировано." : "Cloned.", "success");
        setTimeout(function () { window.location.href = "/projects?view=local"; }, 700);
      }).catch(function (e) {
        cloneForm.querySelector("button").disabled = false;
        window.akesUI.toast(e.message, "error");
      });
    });
  }

  var ghDisconnect = document.querySelector("[data-gh-disconnect]");
  if (ghDisconnect) {
    ghDisconnect.addEventListener("submit", function (evt) {
      evt.preventDefault();
      window.akesUI.confirm({
        title: ru() ? "Отключить GitHub?" : "Disconnect GitHub?",
        message: ru() ? "Сохранённые токены будут удалены с сервера." : "Stored tokens will be deleted from the server.",
        danger: true,
      }).then(function (ok) {
        if (ok) {
          ghDisconnect.dataset.akesConfirmed = "1";
          ghDisconnect.submit();
        }
      });
    });
  }

  window.akesProjectSync = function (id) {
    ghFetch("GET", "/api/projects/" + encodeURIComponent(id) + "/status").then(function (res) {
      var st = res && res.status;
      var msg = st
        ? (ru() ? "Ветка " + st.branch + " · вперёд " + (st.ahead || 0) + " · позади " + (st.behind || 0) + (st.dirty ? " · есть изменения" : " · чисто") : "branch " + st.branch + " · ahead " + (st.ahead || 0) + " · behind " + (st.behind || 0) + (st.dirty ? " · dirty" : " · clean"))
        : (res && res.error) || "";
      window.akesUI.toast(msg || "OK", "success", 6000);
    }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
  };

  window.akesProjectMenu = function (id, btn) {
    var t = ru();
    window.akesUI.prompt({
      title: t ? "Действия с проектом" : "Project actions",
      message: t ? "pull | push | fork | copy:<путь> | copy-nohist:<путь>" : "pull | push | fork | copy:<path> | copy-nohist:<path>",
      value: "pull",
      okText: t ? "Выполнить" : "Run",
    }).then(function (cmd) {
      if (!cmd) return;
      cmd = cmd.trim();
      var p = null;
      if (cmd === "pull") return projectPull(id);
      if (cmd === "push") return projectPush(id);
      if (cmd === "fork") return projectFork(id);
      if (cmd.indexOf("copy-nohist:") === 0) { p = cmd.slice(12); return projectCopy(id, p, false, true); }
      if (cmd.indexOf("copy:") === 0) { p = cmd.slice(5); return projectCopy(id, p, true, false); }
      window.akesUI.toast(t ? "Неизвестная команда" : "Unknown command", "error");
    });
  };

  function projectPull(id) {
    ghFetch("POST", "/api/projects/" + encodeURIComponent(id) + "/pull").then(function (res) {
      window.akesUI.toast(ru() ? "Pull выполнен." : "Pulled.", "success");
    }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
  }
  function projectPush(id) {
    ghFetch("POST", "/api/projects/" + encodeURIComponent(id) + "/push").then(function () {
      window.akesUI.toast(ru() ? "Push выполнен." : "Pushed.", "success");
    }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
  }
  function projectFork(id) {
    ghFetch("POST", "/api/projects/" + encodeURIComponent(id) + "/fork").then(function () {
      window.akesUI.toast(ru() ? "Форк создан." : "Forked.", "success");
    }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
  }
  function projectCopy(id, target, keepHistory, allowReplace) {
    ghFetch("POST", "/api/projects/" + encodeURIComponent(id) + "/copy", {
      target_path: target, keep_history: keepHistory, allow_replace: allowReplace,
    }).then(function () {
      window.akesUI.toast(ru() ? "Копия создана." : "Copy created.", "success");
      setTimeout(function () { window.location.reload(); }, 700);
    }).catch(function (e) {
      if (/already exists/.test(e.message)) {
        window.akesUI.confirm({
          title: ru() ? "Путь существует" : "Target exists",
          message: ru() ? "Заменить существующую папку? Это удалит её содержимое." : "Replace the existing folder? Its contents will be removed.",
          danger: true,
        }).then(function (ok) {
          if (!ok) return;
          ghFetch("POST", "/api/projects/" + encodeURIComponent(id) + "/copy", {
            target_path: target, keep_history: keepHistory, allow_replace: true,
          }).then(function () {
            window.akesUI.toast(ru() ? "Копия создана." : "Copy created.", "success");
            setTimeout(function () { window.location.reload(); }, 700);
          }).catch(function (e2) { window.akesUI.toast(e2.message, "error"); });
        });
        return;
      }
      window.akesUI.toast(e.message, "error");
    });
  }

  /* ---- Workspaces view: worktrees, branches, agent launch ---- */
  var wtProjectID = null;
  window.akesWorktreeLoad = function (id, btn) {
    wtProjectID = id;
    var panel = document.getElementById("akes-wt-panel");
    if (panel) panel.hidden = false;
    if (btn) {
      var title = document.getElementById("akes-wt-title");
      if (title) title.textContent = btn.textContent;
    }
    wtRefresh();
    branchRefresh();
  };

  function wtRefresh() {
    var list = document.getElementById("akes-wt-list");
    if (!list || !wtProjectID) return;
    ghFetch("GET", "/api/projects/" + encodeURIComponent(wtProjectID) + "/worktrees").then(function (res) {
      list.innerHTML = "";
      var wts = (res && res.worktrees) || [];
      wts.forEach(function (wt) {
        var row = document.createElement("div");
        row.className = "row-between gap-sm row-wrap border-bottom pb-sm";
        row.innerHTML = '<div class="min-w-0 row-wrap gap-xs"><strong class="mono text-sm">' + esc(wt.path) + "</strong>" +
          (wt.branch ? '<span class="meta-chip mono text-xs">' + esc(wt.branch) + "</span>" : "") +
          (wt.locked ? '<span class="meta-chip mono text-xs">locked</span>' : "") + "</div>";
        var rm = document.createElement("button");
        rm.type = "button";
        rm.className = "btn btn-sm";
        rm.textContent = ru() ? "Удалить" : "Remove";
        rm.addEventListener("click", function () {
          window.akesUI.confirm({
            title: ru() ? "Удалить worktree?" : "Remove worktree?",
            message: wt.path,
            danger: true,
          }).then(function (ok) {
            if (!ok) return;
            ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/worktrees", { action: "remove", path: wt.path }).then(wtRefresh).catch(function (e) {
              if (/uncommitted/.test(e.message)) {
                window.akesUI.confirm({
                  title: ru() ? "Есть несохранённые изменения" : "Dirty worktree",
                  message: ru() ? "Удалить принудительно вместе с изменениями?" : "Force-remove together with changes?",
                  danger: true,
                }).then(function (ok2) {
                  if (!ok2) return;
                  ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/worktrees", { action: "remove", path: wt.path, force: true }).then(wtRefresh).catch(function (e2) { window.akesUI.toast(e2.message, "error"); });
                });
                return;
              }
              window.akesUI.toast(e.message, "error");
            });
          });
        });
        row.appendChild(rm);
        list.appendChild(row);
      });
      if (!wts.length) list.innerHTML = '<p class="muted text-sm mb-0">' + (ru() ? "Дополнительных worktree нет." : "No additional worktrees.") + "</p>";
    }).catch(function (e) { list.innerHTML = '<p class="muted text-sm">' + esc(e.message) + "</p>"; });
  }

  function branchRefresh() {
    var list = document.getElementById("akes-branch-list");
    if (!list || !wtProjectID) return;
    ghFetch("GET", "/api/projects/" + encodeURIComponent(wtProjectID) + "/branches").then(function (res) {
      list.innerHTML = "";
      var def = (res && res.default) || "";
      ((res && res.branches) || []).forEach(function (b) {
        if (b.remote) return;
        var row = document.createElement("div");
        row.className = "row-between gap-sm row-wrap border-bottom pb-sm";
        row.innerHTML = '<div class="min-w-0 row-wrap gap-xs"><strong class="mono text-sm">' + esc(b.name) + "</strong>" +
          (b.current ? '<span class="meta-chip mono text-xs">current</span>' : "") +
          (b.name === def ? '<span class="meta-chip mono text-xs">default</span>' : "") + "</div>";
        var actions = document.createElement("div");
        actions.className = "toolbar-row gap-xs";
        if (!b.current) {
          var sw = document.createElement("button");
          sw.type = "button";
          sw.className = "btn btn-sm";
          sw.textContent = ru() ? "Переключиться" : "Switch";
          sw.addEventListener("click", function () {
            ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/branches", { action: "switch", name: b.name }).then(branchRefresh).catch(function (e) { window.akesUI.toast(e.message, "error"); });
          });
          actions.appendChild(sw);
          if (b.name !== def) {
            var del = document.createElement("button");
            del.type = "button";
            del.className = "btn btn-sm";
            del.textContent = ru() ? "Удалить" : "Delete";
            del.addEventListener("click", function () {
              window.akesUI.confirm({ title: ru() ? "Удалить ветку?" : "Delete branch?", message: b.name, danger: true }).then(function (ok) {
                if (!ok) return;
                ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/branches", { action: "delete", name: b.name }).then(branchRefresh).catch(function (e) { window.akesUI.toast(e.message, "error"); });
              });
            });
            actions.appendChild(del);
          }
        }
        row.appendChild(actions);
        list.appendChild(row);
      });
      if (!list.children.length) list.innerHTML = '<p class="muted text-sm mb-0">—</p>';
    }).catch(function (e) { list.innerHTML = '<p class="muted text-sm">' + esc(e.message) + "</p>"; });
  }

  var wtAdd = document.querySelector("[data-wt-add]");
  if (wtAdd) {
    wtAdd.addEventListener("submit", function (evt) {
      evt.preventDefault();
      if (!wtProjectID) return;
      var fd = new FormData(wtAdd);
      ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/worktrees", { action: "add", branch: fd.get("branch") }).then(function () {
        wtAdd.reset();
        wtRefresh();
      }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
    });
  }

  var branchCreate = document.querySelector("[data-branch-create]");
  if (branchCreate) {
    branchCreate.addEventListener("submit", function (evt) {
      evt.preventDefault();
      if (!wtProjectID) return;
      var fd = new FormData(branchCreate);
      ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/branches", { action: "create", name: fd.get("branch") }).then(function () {
        branchCreate.reset();
        branchRefresh();
      }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
    });
  }

  var launchForm = document.querySelector("[data-agent-launch]");
  if (launchForm) {
    launchForm.addEventListener("submit", function (evt) {
      evt.preventDefault();
      if (!wtProjectID) return;
      var fd = new FormData(launchForm);
      ghFetch("POST", "/api/projects/" + encodeURIComponent(wtProjectID) + "/launch", {
        agent: fd.get("agent"), title: fd.get("title"), description: fd.get("description"),
      }).then(function () {
        window.akesUI.toast(ru() ? "Задача создана — подтвердите запуск в разделе «Задачи»." : "Task created — approve the run in the Tasks section.", "success", 8000);
        launchForm.reset();
      }).catch(function (e) { window.akesUI.toast(e.message, "error"); });
    });
  }

  // Auto-load repositories when the GitHub view is open and an account is connected.
  var ghBrowser = document.getElementById("akes-gh-browser");
  if (ghBrowser && !ghBrowser.hidden) window.akesGitHubLoadRepos(1);
})();

// Timezone hint (ADR-039): the browser zone is advisory only. It is offered as
// a one-click apply; a configured zone is never silently overwritten (travel,
// VPN, or a second device must not move schedules without explicit consent).
(function () {
  var input = document.getElementById("akes-timezone-input");
  if (!input) return;
  var hint = document.querySelector("[data-timezone-browser-hint]");
  if (!hint) return;
  var browserZone = "";
  try {
    browserZone = (Intl.DateTimeFormat().resolvedOptions() || {}).timeZone || "";
  } catch (e) { /* Intl unavailable: no hint */ }
  if (!browserZone) return;
  var configured = input.getAttribute("data-timezone-set") === "1";
  var effective = input.getAttribute("data-timezone-effective") || "";
  var current = input.getAttribute("data-timezone-current") || "";
  var differs = configured ? (browserZone !== current) : (browserZone !== effective);
  if (!differs) return;
  var isRu = typeof ru === "function" ? ru() : (document.documentElement.lang || "").indexOf("ru") === 0;
  hint.hidden = false;
  hint.textContent = configured
    ? (isRu ? "Похоже, браузер в поясе " + browserZone + ", а в настройках — " + current + ". " : "Your browser reports " + browserZone + " but settings use " + current + ". ")
    : (isRu ? "Браузер определил пояс: " + browserZone + ". " : "Browser detected timezone: " + browserZone + ". ");
  var btn = document.createElement("button");
  btn.type = "button";
  btn.className = "btn btn-sm";
  btn.textContent = isRu ? "Использовать " + browserZone : "Use " + browserZone;
  btn.addEventListener("click", function () {
    input.value = browserZone;
    input.focus();
  });
  hint.appendChild(btn);
})();
