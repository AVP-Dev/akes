(function () {
  "use strict";

  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") : "";
  }

  // Inject CSRF token into HTMX requests if HTMX is loaded.
  document.addEventListener("htmx:configRequest", function (evt) {
    var tok = csrfToken();
    if (tok) {
      evt.detail.headers["X-CSRF-Token"] = tok;
    }
  });

  // Fallback progressive handler for hx-post/hx-get/hx-delete when running offline without CDN HTMX.
  if (typeof window.htmx === "undefined") {
    document.addEventListener("click", function (evt) {
      var el = evt.target.closest("[hx-post],[hx-get],[hx-delete]");
      if (!el || el.tagName === "FORM") return;
      var confirmMsg = el.getAttribute("hx-confirm");
      if (confirmMsg && !window.confirm(confirmMsg)) {
        evt.preventDefault();
        return;
      }
      evt.preventDefault();
      var method = el.hasAttribute("hx-post") ? "POST" : (el.hasAttribute("hx-delete") ? "DELETE" : "GET");
      var url = el.getAttribute("hx-post") || el.getAttribute("hx-delete") || el.getAttribute("hx-get");
      performSwap(el, method, url, null);
    });

    document.addEventListener("submit", function (evt) {
      var form = evt.target.closest("form[hx-post],form[hx-get],form[hx-delete]");
      if (!form) return;
      evt.preventDefault();
      var method = form.hasAttribute("hx-post") ? "POST" : (form.hasAttribute("hx-delete") ? "DELETE" : "GET");
      var url = form.getAttribute("hx-post") || form.getAttribute("hx-delete") || form.getAttribute("hx-get");
      var body = method === "GET" ? null : new FormData(form);
      performSwap(form, method, url, body);
    });
  }

  function performSwap(el, method, url, body) {
    var headers = { "HX-Request": "true" };
    var tok = csrfToken();
    if (tok && method !== "GET") {
      headers["X-CSRF-Token"] = tok;
    }
    fetch(url, { method: method, headers: headers, body: body, credentials: "same-origin" })
      .then(function (resp) { return resp.text().then(function (txt) { return { ok: resp.ok, status: resp.status, html: txt, redirect: resp.headers.get("HX-Redirect") }; }); })
      .then(function (res) {
        if (res.redirect) {
          window.location.href = res.redirect;
          return;
        }
        var targetSel = el.getAttribute("hx-target");
        var target = targetSel ? (targetSel === "this" ? el : document.querySelector(targetSel)) : el;
        var swap = el.getAttribute("hx-swap") || "innerHTML";
        if (!target) return;
        if (swap === "outerHTML") {
          target.outerHTML = res.html;
        } else if (swap === "beforeend") {
          target.insertAdjacentHTML("beforeend", res.html);
        } else {
          target.innerHTML = res.html;
        }
      })
      .catch(function (err) {
        console.error("AKES request failed:", err);
      });
  }

  // Mobile sidebar toggle
  window.akesToggleSidebar = function () {
    var sb = document.getElementById("akes-sidebar");
    if (sb) sb.classList.toggle("open");
  };

  // Code copy helper
  document.addEventListener("click", function (evt) {
    var btn = evt.target.closest("[data-copy-target]");
    if (!btn) return;
    var target = document.getElementById(btn.getAttribute("data-copy-target"));
    if (!target || !navigator.clipboard) return;
    navigator.clipboard.writeText(target.textContent || "");
    btn.textContent = "✓";
  });
})();
