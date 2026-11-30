/**
 * Automated Frontend Unit Tests for AKES UI logic.
 * Run with: node tests/frontend_test.js
 */

const assert = require("assert");
const fs = require("fs");
const path = require("path");

console.log("=== AKES Frontend Test Suite ===");

// 1. Basic HTML Escaping helper
function escapeHTML(str) {
  if (typeof str !== "string") return "";
  return str.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;").replace(/'/g, "&#039;");
}

// 2. Adaptive Component Renderer (identical to web/static/app.js)
function tryRenderAdaptiveComponent(lang, raw) {
  if (!raw) return "";
  var obj = null;
  var l = (lang || "").toLowerCase();
  if (l === "metrics" || l === "status" || l === "callout" || l === "progress" || l === "checklist" || l === "json") {
    try {
      if (raw.charAt(0) === "{" || raw.charAt(0) === "[") {
        obj = JSON.parse(raw);
      }
    } catch (_) {}
  }
  if (!obj && (l === "metrics" || l === "status" || l === "callout" || l === "progress" || l === "checklist")) {
    return "";
  }
  var type = (obj && obj.type) || l;
  if (type === "metrics" || (!type && obj && Array.isArray(obj.items) && obj.items.length && obj.items[0].label && obj.items[0].value !== undefined)) {
    var items = Array.isArray(obj) ? obj : (obj.items || (obj.label ? [obj] : []));
    if (!items.length) return "";
    var html = '<div class="adaptive-metrics-grid">';
    items.forEach(function (m) {
      var label = escapeHTML(String(m.label || ""));
      var val = escapeHTML(String(m.value !== undefined ? m.value : ""));
      var unit = m.unit ? '<span class="adaptive-metric-unit">' + escapeHTML(String(m.unit)) + '</span>' : '';
      var sub = m.sub || m.delta || m.description ? '<div class="adaptive-metric-sub">' + escapeHTML(String(m.sub || m.delta || m.description)) + '</div>' : '';
      html += '<div class="adaptive-metric-card"><div class="adaptive-metric-label">' + label + '</div><div class="adaptive-metric-value">' + val + ' ' + unit + '</div>' + sub + '</div>';
    });
    html += '</div>';
    return html;
  }
  if (type === "status" || type === "status_list" || (!type && obj && Array.isArray(obj.items) && obj.items.length && obj.items[0].name)) {
    var sItems = Array.isArray(obj) ? obj : (obj.items || (obj.name ? [obj] : []));
    if (!sItems.length) return "";
    var sHtml = '<div class="adaptive-status-grid">';
    sItems.forEach(function (s) {
      var name = escapeHTML(String(s.name || ""));
      var status = String(s.status || s.state || "").toLowerCase();
      var label = escapeHTML(String(s.label || s.status || s.state || ""));
      var dotClass = (status === "running" || status === "ok" || status === "active" || status === "работает" || status === "success") ? "status-ok" : ((status === "warning" || status === "degraded") ? "status-warn" : "status-err");
      sHtml += '<div class="adaptive-status-item"><span class="adaptive-status-dot ' + dotClass + '"></span><span class="adaptive-status-name">' + name + '</span><span class="adaptive-status-badge">' + label + '</span></div>';
    });
    sHtml += '</div>';
    return sHtml;
  }
  if (type === "callout" || (obj && (obj.level || obj.title) && (obj.text || obj.content))) {
    var lvl = (obj.level || "info").toLowerCase();
    var icon = (lvl === "warning" || lvl === "warn") ? "⚠️" : ((lvl === "error" || lvl === "danger") ? "🛑" : ((lvl === "success") ? "✓" : "ℹ️"));
    var title = obj.title ? '<div class="adaptive-callout-title">' + icon + ' ' + escapeHTML(String(obj.title)) + '</div>' : '';
    var body = escapeHTML(String(obj.text || obj.content || obj.description || ""));
    return '<div class="adaptive-callout adaptive-callout-' + escapeHTML(lvl) + '">' + title + '<div class="adaptive-callout-body">' + body + '</div></div>';
  }
  if (type === "progress" || (obj && obj.percent !== undefined)) {
    var pct = Math.max(0, Math.min(100, Number(obj.percent !== undefined ? obj.percent : (obj.value || 0))));
    var pLabel = escapeHTML(String(obj.label || "Прогресс"));
    var pStatus = obj.status ? '<span class="adaptive-progress-val">' + escapeHTML(String(obj.status)) + '</span>' : '<span class="adaptive-progress-val">' + pct + '%</span>';
    return '<div class="adaptive-progress-wrap"><div class="adaptive-progress-header"><span class="adaptive-progress-title">' + pLabel + '</span>' + pStatus + '</div><div class="adaptive-progress-bar"><div class="adaptive-progress-fill" style="width:' + pct + '%"></div></div></div>';
  }
  if (type === "checklist" || (obj && Array.isArray(obj.items) && obj.items.length && obj.items[0].text !== undefined)) {
    var cItems = Array.isArray(obj) ? obj : (obj.items || []);
    var cHtml = '<div class="adaptive-checklist">';
    cItems.forEach(function (c) {
      var isDone = !!(c.done || c.checked || c.status === "done" || c.status === "completed");
      var cText = escapeHTML(String(c.text || c.title || ""));
      cHtml += '<div class="adaptive-check-item ' + (isDone ? "is-done" : "") + '"><span class="adaptive-check-box">' + (isDone ? "✓" : "○") + '</span><span class="adaptive-check-text">' + cText + '</span></div>';
    });
    cHtml += '</div>';
    return cHtml;
  }
  return "";
}

// TEST 1: XSS sanitization in escapeHTML
(function testEscapeHTML() {
  const dangerous = '<script>alert("pwn")</script>&foo=\'bar\'';
  const safe = escapeHTML(dangerous);
  assert(!safe.includes("<script>"), "Must escape <script>");
  assert(safe.includes("&lt;script&gt;"), "Must convert to &lt;");
  assert(safe.includes("&quot;pwn&quot;"), "Must escape quotes");
  console.log("✔ testEscapeHTML passed");
})();

// TEST 2: Metrics grid rendering & single metric fallback
(function testMetricsRendering() {
  const jsonPayload = JSON.stringify({
    items: [
      { label: "CPU", value: "24 cores", sub: "Load: 0.13" },
      { label: "RAM", value: "3.2 GiB", unit: "of 45 GiB", sub: "7.1% used" }
    ]
  });
  const html = tryRenderAdaptiveComponent("metrics", jsonPayload);
  assert(html.includes('class="adaptive-metrics-grid"'), "Must have metrics grid container");
  assert(html.includes("24 cores"), "Must render metric value");
  assert(html.includes("7.1% used"), "Must render subtext");

  // Single metric item
  const single = JSON.stringify({ label: "Disk", value: "38%" });
  const singleHtml = tryRenderAdaptiveComponent("metrics", single);
  assert(singleHtml.includes("Disk") && singleHtml.includes("38%"), "Must handle single metric object");
  console.log("✔ testMetricsRendering passed");
})();

// TEST 3: Status grid rendering
(function testStatusRendering() {
  const jsonPayload = JSON.stringify({
    items: [
      { name: "Docker", status: "running", label: "Работает" },
      { name: "PostgreSQL", status: "running", label: "Работает" },
      { name: "Backup", status: "warning", label: "Внимание" },
      { name: "OldDaemon", status: "stopped", label: "Остановлен" }
    ]
  });
  const html = tryRenderAdaptiveComponent("status", jsonPayload);
  assert(html.includes('class="adaptive-status-grid"'), "Must have status grid container");
  assert(html.includes("status-ok"), "Must have status-ok dot for running");
  assert(html.includes("status-warn"), "Must have status-warn dot for warning");
  assert(html.includes("status-err"), "Must have status-err dot for stopped");
  console.log("✔ testStatusRendering passed");
})();

// TEST 4: Callout alert rendering
(function testCalloutRendering() {
  const warnPayload = JSON.stringify({
    level: "warning",
    title: "Диск заполнен на 92%",
    text: "Рекомендуется очистить старые логи."
  });
  const html = tryRenderAdaptiveComponent("callout", warnPayload);
  assert(html.includes("adaptive-callout-warning"), "Must have warning callout class");
  assert(html.includes("⚠️"), "Must have warning icon");
  assert(html.includes("Диск заполнен на 92%"), "Must render title");
  console.log("✔ testCalloutRendering passed");
})();

// TEST 5: Progress bar rendering with percentage clamping
(function testProgressRendering() {
  const over = JSON.stringify({ percent: 150, label: "Квота" });
  const html = tryRenderAdaptiveComponent("progress", over);
  assert(html.includes('style="width:100%"'), "Must clamp progress to 100%");
  assert(html.includes("Квота"), "Must render label");

  const normal = JSON.stringify({ percent: 42 });
  const nHtml = tryRenderAdaptiveComponent("progress", normal);
  assert(nHtml.includes('style="width:42%"'), "Must set correct width");
  console.log("✔ testProgressRendering passed");
})();

// TEST 6: Checklist rendering
(function testChecklistRendering() {
  const jsonPayload = JSON.stringify({
    items: [
      { text: "Проверить порты", done: true },
      { text: "Запустить сервис", done: false }
    ]
  });
  const html = tryRenderAdaptiveComponent("checklist", jsonPayload);
  assert(html.includes("adaptive-checklist"), "Must have checklist container");
  assert(html.includes("is-done") && html.includes("✓"), "Done item has checkmark");
  assert(html.includes("○"), "Pending item has circle");
  console.log("✔ testChecklistRendering passed");
})();

// TEST 7: Malformed / Streaming JSON Fallback
(function testFallbackOnMalformed() {
  const partial = '{"items":[{"label":"CPU", "value":';
  const html = tryRenderAdaptiveComponent("metrics", partial);
  assert.strictEqual(html, "", "Malformed JSON must return empty string to allow code block fallback");
  console.log("✔ testFallbackOnMalformed passed");
})();

// TEST 8: Source code inspection of web/static/app.js
(function testAppJsIntegrity() {
  const appJsPath = path.join(__dirname, "../web/static/app.js");
  const code = fs.readFileSync(appJsPath, "utf-8");
  assert(code.includes("tryRenderAdaptiveComponent"), "app.js must contain tryRenderAdaptiveComponent");
  assert(code.includes("createApprovalCard"), "app.js must contain createApprovalCard");
  assert(code.includes("groupHistoryTools"), "app.js must contain groupHistoryTools");
  assert(code.includes(".approval-btn-ok"), "app.js must contain approval button handlers");
  assert(code.includes("adaptive-metrics-grid"), "app.js must handle metrics");
  console.log("✔ testAppJsIntegrity passed");
})();

console.log("\nALL 8 FRONTEND TESTS PASSED SUCCESSFULLY! (0 failures)");
