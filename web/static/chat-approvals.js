(function () {
  "use strict";

  function bind(csrfToken, isRU, uiToast, onContinuation) {
    function onApprovalDocClick(evt) {
      var okBtn = evt.target.closest(".approval-btn-ok");
      var noBtn = evt.target.closest(".approval-btn-no");
      if (!okBtn && !noBtn) return;
      var isOk = !!okBtn;
      var btn = okBtn || noBtn;
      var aid = btn.getAttribute("data-action-id");
      if (!aid) return;
      var grantMode = btn.getAttribute("data-grant-mode") || "once";
      var card = btn.closest(".approval-card");
      var row = card ? card.querySelector(".approval-actions-row") : null;
      var btns = card ? card.querySelectorAll("button") : [btn];
      btns.forEach(function (b) { b.disabled = true; });
      var ep = isOk ? "approve" : "reject";
      var fetchOpts = {
        method: "POST",
        headers: { "Accept": "application/json", "X-CSRF-Token": csrfToken() },
        credentials: "same-origin"
      };
      if (isOk) {
        fetchOpts.headers["Content-Type"] = "application/json";
        var fileScope = card && card.getAttribute("data-file-scope") === "true";
        function cardArrayAttribute(name) {
          try {
            var value = JSON.parse(card && card.getAttribute(name) || "[]");
            return Array.isArray(value) ? value : [];
          } catch (_) {
            return [];
          }
        }
        function csvValues(selector) {
          return card ? Array.from(card.querySelectorAll(selector)).map(function (el) { return el.value; }).join(",").split(",").map(function (v) { return v.trim(); }).filter(Boolean) : [];
        }
        var expiryField = card && card.querySelector(".approval-grant-expiry");
        fetchOpts.body = JSON.stringify({
          grant_mode: grantMode,
          allowed_commands: fileScope ? cardArrayAttribute("data-suggested-commands") : csvValues(".approval-grant-commands"),
          resource_roots: fileScope ? cardArrayAttribute("data-suggested-resource-roots") : csvValues(".approval-grant-roots"),
          exclusions: fileScope ? [] : csvValues(".approval-grant-exclusions"),
          expiry_minutes: expiryField ? Number(expiryField.value || 0) : 0
        });
      }
      fetch("/api/terminal/actions/" + encodeURIComponent(aid) + "/" + ep, fetchOpts).then(function (r) {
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
          var modeLabel = (d.grant && d.grant.grant_mode) ? (" [" + d.grant.grant_mode + "]") : "";
          if (card && card.getAttribute("data-file-scope") === "true") {
            resBox.textContent = (isRU() ? "Область задачи подтверждена" : "Task scope approved") + modeLabel + ".\n" + (d.output || (isRU() ? "Продолжаю выполнение." : "Continuing the task."));
            uiToast(isRU() ? "Scope подтверждён" : "Scope approved", "success");
          } else {
            resBox.textContent = (isRU() ? "Команда выполнена" : "Command executed") + modeLabel + (isRU() ? " (код " : " (exit ") + d.exit_code + "):\n" + (d.output || "(нет вывода)");
            uiToast(isRU() ? "Команда выполнена" : "Command executed", "success");
          }
        } else {
          resBox.textContent = isRU() ? "Отклонено пользователем." : "Denied by user.";
          uiToast(isRU() ? "Команда отклонена" : "Command denied", "info");
        }
        if (card) card.appendChild(resBox);
        if (d.continuing) onContinuation();
      }).catch(function (err) {
        btns.forEach(function (b) { b.disabled = false; });
        uiToast(err.message, "error");
      });
    }
    document.addEventListener("click", onApprovalDocClick);
    return function () {
      document.removeEventListener("click", onApprovalDocClick);
    };
  }

  window.akesChatApprovals = { bind: bind };
})();
