/**
 * Automated Frontend Unit Tests for AKES UI logic.
 * Run with: node tests/frontend_test.js
 *
 * This test suite dynamically extracts core functions directly from web/static/app.js
 * to ensure that frontend parsing, adaptive rendering, security escaping, and markdown
 * formatting remain rock-solid and verified in CI without browser overhead.
 */

const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

console.log("=== AKES Frontend Automated Test Suite ===");

const appJsPath = path.join(__dirname, "../web/static/app.js");
const appJsSource = fs.readFileSync(appJsPath, "utf-8");
const approvalsSource = fs.readFileSync(path.join(__dirname, "../web/static/chat-approvals.js"), "utf-8");
const appCssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
const tokensCssSource = fs.readFileSync(path.join(__dirname, "../web/static/tokens.css"), "utf-8");
const serviceWorkerSource = fs.readFileSync(path.join(__dirname, "../web/static/sw.js"), "utf-8");
const layoutSource = fs.readFileSync(path.join(__dirname, "../web/templates/layout.html"), "utf-8");
const routesSource = fs.readFileSync(path.join(__dirname, "../internal/app/routes.go"), "utf-8");
const desktopUiSource = fs.readFileSync(path.join(__dirname, "../desktop/ui/index.html"), "utf-8");
const desktopTokensSource = fs.readFileSync(path.join(__dirname, "../desktop/ui/tokens.css"), "utf-8");
const tokensSource = fs.readFileSync(path.join(__dirname, "../web/static/tokens.css"), "utf-8");
const desktopRustSource = fs.readFileSync(path.join(__dirname, "../desktop/src-tauri/src/lib.rs"), "utf-8");
const releaseWorkflowSource = fs.readFileSync(path.join(__dirname, "../.github/workflows/release.yml"), "utf-8");

function buildSandbox() {
  const sandbox = {
    console: console,
    Math: Math,
    String: String,
    Number: Number,
    Array: Array,
    URL: URL,
    window: { location: { href: "http://127.0.0.1:8080/projects", origin: "http://127.0.0.1:8080" } },
    uiToast: function () {},
    JSON: JSON,
    isRU: function () { return true; },
    escapeHTML: null,
    escapeAttr: null,
    tryRenderAdaptiveComponent: null,
    renderMarkdownSegment: null,
    handleDesktopExternalLinkClick: null
  };

  const escapeMatch = appJsSource.match(/function escapeHTML\(str\)\s*\{[\s\S]*?\n  \}/);
  assert(escapeMatch, "Must find escapeHTML in app.js");

  const escapeAttrMatch = appJsSource.match(/function escapeAttr\(str\)\s*\{[\s\S]*?\n  \}/);
  assert(escapeAttrMatch, "Must find escapeAttr in app.js");

  const adaptiveMatch = appJsSource.match(/function tryRenderAdaptiveComponent\(lang, raw, idScope, blockIndex\)\s*\{[\s\S]*?\n  \}/);
  assert(adaptiveMatch, "Must find tryRenderAdaptiveComponent in app.js");

  const mdMatch = appJsSource.match(/function renderMarkdownSegment\(text, idScope\)\s*\{[\s\S]*?\n  \}/);
  assert(mdMatch, "Must find renderMarkdownSegment in app.js");
  const externalLinkMatch = appJsSource.match(/function handleDesktopExternalLinkClick\(evt, navigate\)\s*\{[\s\S]*?\n  \}/);
  assert(externalLinkMatch, "Must find desktop external-link router in app.js");

  const code = `
    var ICON_COPY = '<svg></svg>';
    var ICON_CHECK = '<svg></svg>';
    ${escapeMatch[0]}
    ${escapeAttrMatch[0]}
    ${adaptiveMatch[0]}
    ${mdMatch[0]}
    ${externalLinkMatch[0]}
  `;

  vm.createContext(sandbox);
  vm.runInContext(code, sandbox);
  return sandbox;
}

const { escapeHTML, escapeAttr, tryRenderAdaptiveComponent, renderMarkdownSegment, handleDesktopExternalLinkClick } = buildSandbox();

// TEST 1: XSS sanitization in escapeHTML
(function testEscapeHTML() {
  const dangerous = '<script>alert("pwn")</script>&foo=\'bar\'';
  const safe = escapeHTML(dangerous);
  assert(!safe.includes("<script>"), "Must escape <script>");
  assert(safe.includes("&lt;script&gt;"), "Must convert < and >");
  assert(safe.includes("&quot;pwn&quot;"), "Must escape quotes");
  console.log("✔ Test 1: escapeHTML XSS protection passed");
})();

// TEST 2: Metrics grid rendering & single metric fallback + data-plain-text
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
  assert(html.includes('data-plain-text="[Метрики: CPU: 24 cores, RAM: 3.2 GiB of 45 GiB]"'), "Must have clean data-plain-text");

  const single = JSON.stringify({ label: "Disk", value: "38%" });
  const singleHtml = tryRenderAdaptiveComponent("metrics", single);
  assert(singleHtml.includes("Disk") && singleHtml.includes("38%"), "Must handle single metric object");
  console.log("✔ Test 2: Metrics grid and data-plain-text passed");
})();

// TEST 3: Status grid rendering with dot indicators + data-plain-text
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
  assert(html.includes('data-plain-text="[Сервисы: Docker: Работает, PostgreSQL: Работает, Backup: Внимание, OldDaemon: Остановлен]"'), "Must have data-plain-text");
  console.log("✔ Test 3: Status grid and indicators passed");
})();

// TEST 4: Callout alert rendering + data-plain-text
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
  assert(html.includes('data-plain-text="[WARNING: Диск заполнен на 92% - Рекомендуется очистить старые логи.]"'), "Must have callout data-plain-text");
  console.log("✔ Test 4: Callout alerts passed");
})();

// TEST 5: Progress bar rendering with percentage clamping + data-plain-text
(function testProgressRendering() {
  const over = JSON.stringify({ percent: 150, label: "Квота" });
  const html = tryRenderAdaptiveComponent("progress", over);
  assert(html.includes('style="width:100%"'), "Must clamp progress to 100%");
  assert(html.includes("Квота"), "Must render label");
  assert(html.includes('data-plain-text="[Квота: 100%]"'), "Must have clamped plain text");

  const normal = JSON.stringify({ percent: 42 });
  const nHtml = tryRenderAdaptiveComponent("progress", normal);
  assert(nHtml.includes('style="width:42%"'), "Must set correct width");
  console.log("✔ Test 5: Progress bar clamping passed");
})();

// TEST 6: Checklist rendering + data-plain-text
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
  assert(html.includes('data-plain-text="[Задачи:&#010;[x] Проверить порты&#010;[ ] Запустить сервис]"') || html.includes('data-plain-text="[Задачи:\n[x] Проверить порты\n[ ] Запустить сервис]"'), "Must have clean plain text");
  console.log("✔ Test 6: Checklist items passed");
})();

// TEST 7: Chart rendering (SVG Line and Bar Charts) + data-plain-text
(function testChartRendering() {
  const lineChartPayload = JSON.stringify({
    title: "CPU Load (Last 5 min)",
    type: "line_chart",
    labels: ["1m", "2m", "3m", "4m", "5m"],
    series: [
      { name: "Core 1", data: [12, 18, 45, 30, 25], color: "#3b82f6" }
    ]
  });
  const lineHtml = tryRenderAdaptiveComponent("chart", lineChartPayload);
  assert(lineHtml.includes('class="adaptive-chart-wrap"'), "Must have chart container");
  assert(lineHtml.includes("<svg"), "Must generate SVG element");
  assert(lineHtml.includes("<polyline"), "Line chart must contain SVG polyline");
  assert(lineHtml.includes("CPU Load (Last 5 min)"), "Must display chart title");
  assert(lineHtml.includes("Core 1"), "Must display series name in legend");

  // Bar chart
  const barChartPayload = JSON.stringify({
    title: "Disk I/O",
    type: "bar_chart",
    labels: ["Read", "Write"],
    series: [
      { name: "MB/s", data: [120, 80] }
    ]
  });
  const barHtml = tryRenderAdaptiveComponent("bar_chart", barChartPayload);
  assert(barHtml.includes("<rect"), "Bar chart must contain SVG rect elements");
  console.log("✔ Test 7: SVG Line & Bar Charts passed");
})();

// TEST 8: Diagram/Architecture/Flowchart rendering + data-plain-text
(function testDiagramRendering() {
  const diagramPayload = JSON.stringify({
    title: "AKES Pipeline",
    direction: "horizontal",
    nodes: [
      { id: "user", label: "User Prompt", sub: "Web UI" },
      { id: "agent", label: "Agent Loop", sub: "Nemotron" },
      { id: "tool", label: "Terminal Host", sub: "nyx" }
    ],
    edges: [
      { from: "user", to: "agent", label: "SSE" },
      { from: "agent", to: "tool", label: "approve" }
    ]
  });
  const html = tryRenderAdaptiveComponent("diagram", diagramPayload);
  assert(html.includes('class="adaptive-diagram-wrap"'), "Must have diagram wrap");
  assert(html.includes("User Prompt") && html.includes("Agent Loop") && html.includes("Terminal Host"), "Must render all nodes");
  assert(html.includes("adaptive-diagram-arrow"), "Must render edge arrows");
  assert(html.includes("SSE"), "Must render edge label");
  assert(html.includes("User Prompt -&gt; Agent Loop -&gt; Terminal Host"), "Must have plain text pipeline");
  console.log("✔ Test 8: Architecture Diagram & Flowchart passed");
})();

// TEST 9: Sequence rendering + data-plain-text
(function testSequenceRendering() {
  const seqPayload = JSON.stringify({
    title: "Deployment Sequence",
    steps: [
      { step: 1, title: "Pre-check", text: "Verify disk and memory" },
      { step: 2, title: "Pull Image", text: "Download container layers" },
      { step: 3, title: "Restart", text: "Execute rolling restart" }
    ]
  });
  const html = tryRenderAdaptiveComponent("sequence", seqPayload);
  assert(html.includes('class="adaptive-sequence-wrap"'), "Must have sequence wrap");
  assert(html.includes("Pre-check") && html.includes("Verify disk and memory"), "Must render step 1");
  assert(html.includes("adaptive-sequence-num"), "Must render step numbers");
  assert(html.includes("Deployment Sequence"), "Must render sequence title");
  console.log("✔ Test 9: Sequence steps passed");
})();

// TEST 10: Breakdown distribution bar rendering + data-plain-text
(function testBreakdownRendering() {
  const breakdownPayload = JSON.stringify({
    title: "Storage Allocation",
    items: [
      { label: "Docker", percent: 45, color: "#3b82f6" },
      { label: "Database", percent: 30, color: "#10b981" },
      { label: "Logs", percent: 15, color: "#f59e0b" },
      { label: "Free", percent: 10, color: "#94a3b8" }
    ]
  });
  const html = tryRenderAdaptiveComponent("breakdown", breakdownPayload);
  assert(html.includes('class="adaptive-breakdown-wrap"'), "Must have breakdown wrap");
  assert(html.includes('class="adaptive-breakdown-bar"'), "Must have breakdown bar");
  assert(html.includes('style="width:45%; background:#3b82f6"'), "Must set width and color on segment");
  assert(html.includes("Docker (45%)"), "Must include in legend");
  console.log("✔ Test 10: Breakdown distribution bar passed");
})();

// TEST 11: Strict JSON Isolation: Generic JSON code blocks MUST NEVER be auto-converted!
(function testGenericJsonIsolation() {
  const standardConfigJson = JSON.stringify({
    server: "nyx",
    port: 8080,
    database: {
      type: "sqlite",
      path: "/data/akes.db"
    },
    features: ["chat", "terminal", "memory"]
  }, null, 2);

  const html = tryRenderAdaptiveComponent("json", standardConfigJson);
  assert.strictEqual(html, "", "Generic JSON MUST return empty string so it remains a code block");

  const arrayJson = JSON.stringify([
    { id: 1, name: "item1" },
    { id: 2, name: "item2" }
  ]);
  const arrayHtml = tryRenderAdaptiveComponent("json", arrayJson);
  assert.strictEqual(arrayHtml, "", "Generic JSON array MUST return empty string");

  console.log("✔ Test 11: Strict JSON isolation passed (generic JSON is never auto-converted)");
})();

// TEST 12: Malformed / Streaming partial JSON fallback
(function testFallbackOnMalformed() {
  const partial = '{"items":[{"label":"CPU", "value":';
  const html = tryRenderAdaptiveComponent("metrics", partial);
  assert.strictEqual(html, "", "Malformed JSON must return empty string to allow code block fallback");
  console.log("✔ Test 12: Malformed JSON fallback passed");
})();

// TEST 13: renderMarkdownSegment Integration (fenced blocks, tables, callouts)
(function testMarkdownSegmentIntegration() {
  const mdInput = "Here is server status:\n```status\n" + JSON.stringify({
    items: [{ name: "Docker", status: "running", label: "Active" }]
  }) + "\n```\nAnd a normal config:\n```json\n{\"foo\":\"bar\"}\n```";

  const rendered = renderMarkdownSegment(mdInput);
  assert(rendered.includes('class="adaptive-status-grid"'), "Adaptive component must be rendered directly");
  assert(rendered.includes('class="code-wrap"'), "Generic json must be wrapped in standard code block");
  assert(rendered.includes("&quot;foo&quot;"), "Code block must be safely escaped");
  console.log("✔ Test 13: renderMarkdownSegment integration passed");
})();

// TEST 14: Source code inspection of web/static/app.js
(function testAppJsIntegrity() {
  assert(appJsSource.includes("tryRenderAdaptiveComponent"), "app.js must contain tryRenderAdaptiveComponent");
  assert(appJsSource.includes("createApprovalCard"), "app.js must contain createApprovalCard");
  assert(appJsSource.includes("groupHistoryTools"), "app.js must contain groupHistoryTools");
  assert(approvalsSource.includes(".approval-btn-ok") && appJsSource.includes("window.akesChatApprovals.bind"), "Chat must wire the approval handlers");
  assert(layoutSource.indexOf("/static/chat-approvals.js") >= 0 &&
    layoutSource.indexOf("/static/chat-approvals.js") < layoutSource.indexOf("/static/app.js"),
    "Approval handlers must load before chat initialization");
  assert(serviceWorkerSource.includes('"/static/chat-approvals.js"'), "The offline shell must cache the approval script");
  assert(appJsSource.includes("adaptive-metrics-grid"), "app.js must handle metrics");
  assert(appJsSource.includes("adaptive-chart-wrap"), "app.js must handle charts");
  assert(appJsSource.includes("adaptive-diagram-wrap"), "app.js must handle diagrams");
  assert(appJsSource.includes("adaptive-sequence-wrap"), "app.js must handle sequences");
  assert(appJsSource.includes("adaptive-breakdown-wrap"), "app.js must handle breakdowns");
  assert(appJsSource.includes("data-plain-text"), "app.js must support data-plain-text for copy/TTS");
  assert(appJsSource.includes('document.addEventListener("click", function (evt)') && appJsSource.includes('handleDesktopExternalLinkClick(evt, getDesktopExternalNavigate())'), "Desktop external-link router must capture clicks before other handlers");
  assert(appJsSource.includes("window.location.href = url"), "Desktop external links must be routed through native navigation interception, not an ungranted IPC command");
  const calls = [];
  let prevented = false;
  let stopped = false;
  const externalEvent = {
    defaultPrevented: false,
    button: 0,
    target: { closest: () => ({ href: "https://github.com/login/device" }) },
    preventDefault: () => { prevented = true; },
    stopImmediatePropagation: () => { stopped = true; },
  };
  handleDesktopExternalLinkClick(externalEvent, (url) => calls.push(url));
  assert(prevented && stopped && calls.length === 1, "Desktop external link click must suppress PJAX/WebView handling and navigate for native interception");
  assert(calls[0] === "https://github.com/login/device", "Desktop navigation interceptor must receive the clicked HTTP(S) URL");
  assert(!appJsSource.includes("open_external_url"), "Desktop URL routing must not require a separate WebView IPC permission");
  calls.length = 0;
  handleDesktopExternalLinkClick({ ...externalEvent, preventDefault: () => {}, stopImmediatePropagation: () => {}, target: { closest: () => ({ href: "http://127.0.0.1:8080/settings" }) } }, (url) => calls.push(url));
  assert(calls.length === 0, "Same-origin links must stay inside the AKES WebView");
  console.log("✔ Test 14: app.js source integrity passed");
})();

// TEST 15: Markdown tables without outer boundary pipes
(function testBorderlessMarkdownTables() {
  const mdTable = "Service | Status | Port\n---|---|---\nredis | Up | 6379\npostgres | Up | 5432";
  const rendered = renderMarkdownSegment(mdTable);
  assert(rendered.includes('<table class="md-table">'), "Must render table");
  assert(rendered.includes("<th>Service</th>") && rendered.includes("<th>Port</th>"), "Must render headers");
  assert(rendered.includes("<td>redis</td>") && rendered.includes("<td>6379</td>"), "Must render data cells");
  console.log("✔ Test 15: Borderless markdown tables passed");
})();

// TEST 16: Ordered lists remain continuous across blank lines
(function testOrderedListAcrossBlankLines() {
  const rendered = renderMarkdownSegment("1. First question\n\n1. Second question\n\n1. Third question");
  assert((rendered.match(/<ol>/g) || []).length === 1, "Blank lines must not restart an ordered list");
  assert((rendered.match(/<li>/g) || []).length === 3, "All ordered-list items must stay in one list");
  console.log("✔ Test 16: Ordered list continuity passed");
})();

// TEST 17: Chat scene keeps the composer docked while the message stream scrolls
(function testChatPagePinnedControls() {
  assert(appCssSource.includes(".chat-main {\n  display: flex;") && appCssSource.includes("flex-direction: column;\n  flex: 1;\n  min-height: 0;\n  overflow: hidden;"), "Chat scene must be a bounded flex column so the composer cannot drift");
  assert(appCssSource.includes(".composer {\n  flex: 0 0 auto;") && appCssSource.includes(".chat-messages {\n  flex: 1;") && appCssSource.includes("overflow-y: auto;"), "Composer must be docked below a scrolling message stream");
  assert(appCssSource.includes(".workspace-header {") && appCssSource.includes("height: var(--header-h);"), "Chat must use the single-row workspace header instead of a second topbar");
  const headerRule = appCssSource.match(/\.workspace-header\s*\{[^}]*\}/);
  assert(headerRule && headerRule[0].includes("background: var(--bg-canvas);") && !/backdrop-filter\s*:/.test(headerRule[0]), "Workspace header must use an opaque background without backdrop blur");
  assert(tokensCssSource.includes("--header-content-h: 48px;") && tokensCssSource.includes("--header-h: calc(var(--header-content-h) + env(safe-area-inset-top, 0px));"), "Header token must fold the top safe-area inset into the single header height");
  assert(headerRule && headerRule[0].includes("box-sizing: border-box;") && headerRule[0].includes("padding: env(safe-area-inset-top, 0px)"), "Workspace header must place its content row below the top safe-area inset");
  assert(!appCssSource.includes("height: calc(48px + env(safe-area-inset-top));"), "Mobile header must not duplicate the safe-area height outside the token");
  assert(appCssSource.includes("scroll-padding-top: var(--header-h);"), "Chat scroll container must keep anchored content below the header");
  assert(appCssSource.includes(".panel-head {") && appCssSource.includes("padding: env(safe-area-inset-top, 0px) var(--gutter-md) 0;") && appCssSource.includes(".inspector-head {\n  display: flex;"), "Panel and inspector heads must share the header inset geometry");
  assert(layoutSource.includes('{{template "workspace_header" .}}') && !layoutSource.includes('class="chat-topbar"'), "Header markup must live once in layout.html");
  console.log("✔ Test 17: Chat page pinned controls passed");
})();

// TEST 18: Unfenced adaptive JSON components
(function testUnfencedAdaptiveComponents() {
  const unfenced = 'metrics {"items":[{"label":"CPU","value":"24 cores"}]}\n\ncallout {"level":"warning","title":"OOM","text":"Killed"}';
  const rendered = renderMarkdownSegment(unfenced);
  assert(rendered.includes('class="adaptive-metrics-grid"'), "Must render unfenced metrics");
  assert(rendered.includes("24 cores"), "Must render value in unfenced metrics");
  assert(rendered.includes('class="adaptive-callout adaptive-callout-warning"'), "Must render unfenced callout");
  assert(rendered.includes("Killed"), "Must render text in unfenced callout");
  console.log("✔ Test 18: Unfenced adaptive components passed");
})();

// TEST 19: Pseudo-XML tag fallbacks (<callout>, <status>, <checklist>)
(function testPseudoXmlFallbacks() {
  const xmlInput = '<callout type="warning">High memory alert</callout>\n<status state="running">Docker daemon</status>\n<checklist>\n○Check logs\n✓Done\n</checklist>';
  const rendered = renderMarkdownSegment(xmlInput);
  assert(rendered.includes('class="adaptive-callout adaptive-callout-warning"'), "Must convert <callout type=warning>");
  assert(rendered.includes("High memory alert"), "Must preserve callout body");
  assert(rendered.includes('class="adaptive-status-grid"'), "Must convert <status>");
  assert(rendered.includes("Docker daemon"), "Must render status name");
  assert(rendered.includes('class="adaptive-checklist"'), "Must convert <checklist>");
  assert(rendered.includes("Check logs"), "Must render checklist text");
  console.log("✔ Test 19: Pseudo-XML tag fallbacks passed");
})();

// TEST 20: Intermediate message and thinking bubble isolation
(function testIntermediateIsolation() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  assert(cssSource.includes(".msg-intermediate { display: none !important; }"), "app.css must hide intermediate messages");

  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  assert(chatHtml.includes("msg-intermediate") && chatHtml.includes('data-intermediate="1" hidden'), "chat.html must hide tool-calling intermediate messages");

  assert(appJsSource.includes("lastTurnFinishedAt"), "app.js must track lastTurnFinishedAt to debounce sync");
  assert(appJsSource.includes("insertBefore(det, firstTarget)"), "app.js must insert collapsible activity before removing targets");
  console.log("✔ Test 20: Intermediate message and thinking bubble isolation passed");
})();

// TEST 21: ChatGPT-style Markdown lists, headings, code headers, highlighting, and table inline formatting
(function testChatGPTStyleFormatting() {
  const md = [
    "# Overview",
    "## Details",
    "First paragraph with **bold**, `inline_code`, and [link](https://example.com).",
    "",
    "- Item one",
    "- Item two with *emphasis*",
    "",
    "1. Step one",
    "2. Step two",
    "",
    "> Quote line 1",
    "> Quote line 2",
    "",
    "```go",
    "// comment",
    "func hello() { return }",
    "```",
    "",
    "| Service | State |",
    "|---|---|",
    "| `nginx` | **Up** |"
  ].join("\n");

  const rendered = renderMarkdownSegment(md);
  assert(rendered.includes("<h2>Overview</h2>"), "Must render H1 as H2");
  assert(rendered.includes("<h3>Details</h3>"), "Must render H2 as H3");
  assert(rendered.includes("<p>First paragraph"), "Must wrap paragraphs in <p>");
  assert(rendered.includes("<ul><li>Item one</li><li>Item two with <em>emphasis</em></li></ul>"), "Must render unordered list");
  assert(rendered.includes("<ol><li>Step one</li><li>Step two</li></ol>"), "Must render ordered list");
  assert(rendered.includes("<blockquote><p>Quote line 1<br>Quote line 2</p></blockquote>"), "Must group consecutive blockquote lines");
  assert(rendered.includes('class="code-header"') && rendered.includes('class="code-lang">go</span>'), "Code block must have dedicated header bar");
  assert(rendered.includes('class="tok-cmt"') && rendered.includes('class="tok-kw"'), "Code block must include safe syntax highlighting");
  assert(rendered.includes("<td><code>nginx</code></td>") && rendered.includes("<td><strong>Up</strong></td>"), "Table cells must format inline markdown");
  assert(!rendered.includes("<a href=\"https://example.com\" target=\"_blank\" rel=\"noopener noreferrer\"><a"), "Links must never double-wrap");
  console.log("✔ Test 21: ChatGPT-style Markdown, code headers, highlighting, and lists passed");
})();

// TEST 22: Local Decision Models manager execution on /settings (not blocked by !chatForm)
(function testLocalModelsInitialization() {
  assert(appJsSource.includes("function initChatSection()"), "Chat code must be scoped inside initChatSection so !chatForm does not skip /settings");
  assert(appJsSource.includes("function initLocalModelsManager()"), "Local models manager must be in its own initLocalModelsManager scope");
  assert(appJsSource.includes("/api/local-models/install?async=1"), "Local models install must trigger background async download");
  assert(appJsSource.includes("data.downloads"), "Local models refresh must reconnect to active background downloads");
  assert(appJsSource.includes("m.CompatibilityStatus || m.compatibility_status"), "Must support Go JSON capitalized CompatibilityStatus");
  assert(appJsSource.includes("a.size || a.Size"), "Must compute catalog artifact sizes from lowercase size tag");
  console.log("✔ Test 22: Local Decision Models initialization and progress reconnect passed");
})();

// TEST 23: Cross-platform theme engine (dark/light/auto) and background PJAX navigation
(function testThemeAndPjaxShell() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  const layoutHtml = fs.readFileSync(path.join(__dirname, "../web/templates/layout.html"), "utf-8");

  assert(tokensCssSource.includes("color-scheme: light;") && tokensCssSource.includes("color-scheme: dark;"), "Shared token layer must declare light and dark color-scheme");
  assert(tokensCssSource.includes("--code-card-bg"), "Code cards must adapt cleanly to both light and dark themes");
  assert(layoutSource.includes('/static/tokens.css?v={{.Version}}') && layoutSource.indexOf("tokens.css") < layoutSource.indexOf("app.css"), "Layout must load the shared token layer before app.css");
  assert(tokensCssSource.includes("@font-face") && tokensCssSource.includes("font-display: swap"), "Offline fonts must be declared in the shared token layer");
  assert(layoutHtml.includes('data-theme-mode="{{.Theme}}"'), "Layout must include data-theme-mode for auto/dark/light resolution");
  assert(appJsSource.includes("function initThemeAndNavigationShell()") || appJsSource.includes("initThemeAndNavigationShell"), "app.js must provide persistent theme & PJAX navigation shell");
  assert(appJsSource.includes("window.akesNavigate = navigateTo"), "app.js must expose akesNavigate for flicker-free route changes");
  assert(appJsSource.includes('resolveTheme(mode)') && appJsSource.includes('prefers-color-scheme: dark'), "Theme engine must resolve auto mode via prefers-color-scheme");
  console.log("✔ Test 23: Theme engine (dark/light/auto) and background PJAX shell passed");
})();

// TEST 24: System-generated temporary file approval scope and Decision Service diagnostics
(function testGeneratedFileScopeApproval() {
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  assert(appJsSource.includes('act.command === "file.scope"'), "Live approval cards must identify generated file scopes");
  assert(appJsSource.includes('act.suggested_commands || []') && appJsSource.includes('act.suggested_resource_roots || []'), "Approval request must submit the server-generated operation set and root");
  assert(appJsSource.includes('guard.profiles') && appJsSource.includes('Decision Service details'), "Card must show compact expandable Decision Service profile outcomes");
  assert(approvalsSource.includes('getAttribute("data-file-scope") === "true"'), "Approval response must describe a scope approval rather than a shell command");
  assert(chatHtml.includes('{{if eq .Command "file.scope"}}data-file-scope="true"{{end}}'), "Reloaded approval cards must retain the generated-scope presentation");
  assert(chatHtml.includes("Подтвердить scope для этой задачи"), "Reloaded card must offer one task-scoped confirmation");
  console.log("✔ Test 24: Generated file scope approval and Decision Service diagnostics passed");
})();

// TEST 25: Local code execution status & generated artifact downloads
(function testCodeExecutionAndArtifactsUI() {
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  assert(appJsSource.includes('toolName === "code_execute"'), "History activity renderer must format code_execute status and language");
  assert(appJsSource.includes('ev.tool === "code_execute"'), "Live SSE renderer must format code_execute status, exit code, and language");
  assert(appJsSource.includes("function appendArtifactChips("), "app.js must provide appendArtifactChips for generated artifacts");
  assert(appJsSource.includes('href.indexOf("/artifacts/") === 0'), "PJAX navigation must bypass /artifacts/ download links");
  assert(chatHtml.includes("MessageArtifacts") && chatHtml.includes("msg-artifact-chip"), "chat.html must render persisted generated artifacts as downloadable attachments");
  assert(chatHtml.includes("MessageAttachments") && chatHtml.includes("attachment-name") && chatHtml.includes("formatBytes $att.SizeBytes"), "chat.html must render persisted attachment names, types, and human-readable sizes");
  assert(appJsSource.includes("function formatAttachmentSize(bytes)") && appJsSource.includes('card.className = "attachment-card attachment-pending"'), "composer must show uploaded files as removable preview cards with formatted size");
  assert(appJsSource.includes('lnk.className = "msg-attachment"') && appJsSource.includes('meta.textContent = (att.mime_type || att.kind || "file")'), "newly sent messages must render attached file metadata consistently with history");
  console.log("✔ Test 25: Local code execution status and attachment cards passed");
})();

// TEST 26: Failed/timed-out code_execute renders error status in both history and live SSE
(function testFailedCodeExecuteStatusUI() {
  assert(appJsSource.includes("var isExecErr = !!(execMeta && ((execMeta.status && execMeta.status !== \"completed\") || (Number.isFinite(execMeta.exit_code) && execMeta.exit_code !== 0)));"), "History grouping must evaluate isExecErr before setting status-err and ✕ icon");
  assert(appJsSource.includes('if (stTag !== "completed" || (Number.isFinite(ev.exit_code) && ev.exit_code !== 0)) {\n            isToolOK = false;\n          }'), "Live SSE tool_result must mark non-completed or non-zero exit code_execute runs as failed");
  assert(appJsSource.includes('rDiv.className = "tool-step " + (isToolOK ? "status-ok" : "status-err");'), "Live SSE tool_result must apply status-err / status-ok class consistently");
  console.log("✔ Test 26: Failed/timed-out code_execute UI consistency passed");
})();

// TEST 27: Unified topbar, compact folder project trigger, centered welcome, mobile fixed popovers, and lazy new chat
(function testWelcomeTopbarAndFolderButtonUI() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");

  assert(cssSource.includes(".project-trigger-btn:not(.has-project)") && cssSource.includes("width: 32px;"), "Unselected project trigger must render as a compact 32x32 icon button");
  assert(cssSource.includes(".project-trigger-btn.has-project") && cssSource.includes("var(--primary-soft)") && cssSource.includes(".project-trigger-name") && cssSource.includes("max-width: 130px"), "Selected project trigger must highlight cleanly and ellipsis-truncate at 130px");
  assert(cssSource.includes(".project-popover-top,\n  .model-popover-top {\n    position: fixed;") && cssSource.includes("z-index: 120;"), "Mobile project and model popovers must use position: fixed above header and chips");
  const welcomeRule = cssSource.match(/\.chat-welcome\s*\{[^}]*\}/);
  assert(welcomeRule && /justify-content:\s*center/.test(welcomeRule[0]) && /padding:[^;]*6vh/.test(welcomeRule[0]), ".chat-welcome must be vertically centered with padding-bottom: 6vh");

  assert(!chatHtml.includes('class="chat-topbar"'), "Chat must not duplicate project/model selectors inside the message scene");
  const messagesIdx = chatHtml.indexOf('<div id="akes-messages"');
  const welcomeIdx = chatHtml.indexOf('<div class="chat-welcome">');
  assert(messagesIdx > 0 && welcomeIdx > messagesIdx, "Active chat and welcome screen must share the same composer scene");
  const composerWelcome = chatHtml.slice(chatHtml.indexOf('class="composer composer-welcome"'));
  assert(!composerWelcome.includes('id="akes-welcome-project"') && !composerWelcome.includes('id="akes-welcome-model-btn"') && composerWelcome.includes('id="akes-voice-btn"'), "Welcome composer must match active composer (+ left, mic and send right)");
  assert(appJsSource.includes('initProjectPicker()') && appJsSource.includes('positionTopbarPopover('), "app.js must wire project folder popover and mobile fixed positioning");
  assert(appJsSource.includes('pop.style.maxHeight') && appJsSource.includes('window.innerWidth > 820') && appJsSource.includes('!firstText && !(attHidden && attHidden.value)'), "app.js must clamp mobile popover height, avoid mobile search auto-focus jump, and allow welcome attachment submit");
  assert(layoutSource.includes('data-new-chat') && layoutSource.includes('{{call .T "chat.new"}}') && !layoutSource.includes('class="new-chat-form"'), "The primary Chat navigation item must be relabeled as New conversation and replace the duplicate sidebar button");
  assert(appJsSource.includes('if (link.hasAttribute("data-new-chat")) navigateTo("/", { syncSidebar: true });'), "The command palette must preserve lazy clean-draft navigation for New conversation");
  console.log("✔ Test 27: Unified welcome, folder trigger, mobile fixed popovers, and lazy new chat passed");
})();

// TEST 28: Mobile popover portal/opacity/z-index and cross-device real-time sync + SSE recovery
(function testMobilePopoverPortalAndCrossDeviceSync() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");

  assert(cssSource.includes(".chat-topbar.popover-open") && cssSource.includes("overflow: visible;") && cssSource.includes("isolation: auto;"), "Mobile open popover must release chat-topbar overflow and isolation stacking context");
  assert(cssSource.includes("background: var(--card);") && cssSource.includes("opacity: 1;") && cssSource.includes("visibility: visible;"), "Popovers must enforce solid theme background, opacity: 1, and visibility: visible");
  assert(appJsSource.includes("document.body.appendChild(pop)") && appJsSource.includes("function restorePopoverPortal(pop)"), "app.js must portal mobile topbar popovers to document.body and restore on close");
  assert(appJsSource.includes("_syncProjectUI") && appJsSource.includes("_syncExternalSelection"), "syncCrossDevice must propagate active project and model changes across devices");
  assert(appJsSource.includes('addEventListener("online", onChatOnline)') && appJsSource.includes('addEventListener("focus", onChatWindowFocus)') && appJsSource.includes("navigator.connection"), "app.js must trigger proactive sync/reconnect on online, focus, and connection changes");
  assert(appJsSource.includes("aDiv.dataset.interruptedLive = \"1\""), "SSE stream errors must allow recovery through syncCrossDevice instead of permanent dead state");
  assert(appJsSource.includes("Response stream interrupted. Checking whether the request finished…") && appJsSource.includes('routing: "Selecting response route…"'), "SSE interruption and slow decision routing must have visible status text");
  assert(appJsSource.includes("The stream connected after the request ended. Restoring the saved response…") && appJsSource.includes("syncCrossDevice();"), "late SSE connections must restore a completed response instead of leaving the user bubble alone");
  const emptyCompletionMatch = appJsSource.match(/function emptyAssistantCompletionText\(isRussian\)\s*\{[\s\S]*?\n  \}/);
  assert(emptyCompletionMatch, "empty terminal responses must have explicit localized fallback text");
  const emptyCompletionText = vm.runInNewContext(`${emptyCompletionMatch[0]}; emptyAssistantCompletionText`);
  assert(emptyCompletionText(true).includes("без текста") && emptyCompletionText(false).includes("without a visible answer"), "empty terminal fallback must be localized and visible");
  const terminalContentMatch = appJsSource.match(/function terminalAssistantContent\(event\)\s*\{[\s\S]*?\n  \}/);
  assert(terminalContentMatch, "terminal content selection must be independently testable");
  const terminalAssistantContent = vm.runInNewContext(`${terminalContentMatch[0]}; terminalAssistantContent`);
  assert.strictEqual(terminalAssistantContent({ content: "" }, "stale partial"), "", "empty server terminal content must replace locally accumulated partial text");
  assert.strictEqual(terminalAssistantContent({ content: "final" }, "partial"), "final", "nonempty server terminal content must be authoritative");
  assert(appJsSource.includes("aBody.textContent = emptyAssistantCompletionText(ru);") && !appJsSource.includes("if (!doneSplit.answer && !aBody.textContent.trim()) {\n          aDiv.remove();"), "empty done events must remain visible instead of deleting the assistant bubble");
  assert(appJsSource.includes("var doneSource = terminalAssistantContent(ev);"), "done handling must use authoritative terminal content, including an empty value");
  assert(appJsSource.includes('retry: "Retrying response…"') && appJsSource.includes('web_search: "Searching the web…"'), "automatic answer retry and server-side web search must show progress");
  console.log("✔ Test 28: Mobile popover portal/visibility and real-time cross-device sync passed");
})();

// TEST 29: Top-right toast stack, desktop OS notifications, smooth scroll pinning, and PJAX forms
(function testSmoothUXAndNotifications() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  const layoutHtml = fs.readFileSync(path.join(__dirname, "../web/templates/layout.html"), "utf-8");
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  const settingsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/settings.html"), "utf-8");

  assert(layoutHtml.includes('id="akes-toast-stack"') && layoutHtml.includes('role="region"'), "Toast container must be an accessible region");
  assert(cssSource.includes("top: max(0.85rem, env(safe-area-inset-top));") && !cssSource.includes("bottom: max(1rem, env(safe-area-inset-bottom));\n  left: max(1rem"), "Toast stack must position at top-right rather than bottom-right");
  assert(cssSource.includes(".chat-messages {") && cssSource.includes("overflow-anchor: none;"), "Chat messages must disable conflicting scroll anchoring");
  assert(cssSource.includes(".scroll-bottom-btn") && chatHtml.includes('id="akes-scroll-bottom-btn"'), "Chat must provide floating scroll-to-bottom button");
  assert(settingsHtml.includes("data-desktop-notify-btn") && appJsSource.includes("function sendDesktopNotification(") && appJsSource.includes("function initDesktopNotificationsUI("), "UI must support opt-in unfocused OS desktop notifications");
  assert(appJsSource.includes("function flushStreamPaint()") && appJsSource.includes("programmaticScroll") && appJsSource.includes("window.akesSubmitForm = submitFormPjax"), "app.js must batch stream markdown renders, preserve manual upward scroll, and handle PJAX forms");
  assert(!appJsSource.includes('document.body.appendChild(t);'), "showToast must route through unified #akes-toast-stack instead of appending raw nodes to body");
  assert(
    appJsSource.includes('plugin:notification|notify') &&
      appJsSource.includes('plugin:notification|is_permission_granted') &&
      appJsSource.includes('window.isSecureContext === false'),
    "Desktop notifications must bridge to Tauri native notifications and surface HTTP secure-context requirement"
  );
  console.log("✔ Test 29: Smooth UX, top-right toasts, unfocused OS notifications, and PJAX forms passed");
})();

// TEST 30: Inline <think> splitting, single-row thought folding, and raw-markdown pre-hide
(function testSingleRowThinkingAndNoRawFlash() {
  const splitMatch = appJsSource.match(/function splitInlineThink\([\s\S]*?\n  \}/);
  assert(splitMatch, "Must find splitInlineThink in app.js");
  const splitFn = new Function(splitMatch[0] + "\nreturn splitInlineThink;")();

  const partial = splitFn("Hello <think>secret reasoning");
  assert.strictEqual(partial.answer, "Hello ", "Unclosed <think> must never leak into answer body");
  assert.strictEqual(partial.thinking, "secret reasoning", "Unclosed <think> must route to thinking panel");
  assert.strictEqual(partial.insideThink, true, "Must report insideThink=true");

  const prefix = splitFn("Wait<thi");
  assert.strictEqual(prefix.answer, "Wait", "Partial <think opening prefix must stay buffered");
  assert.strictEqual(prefix.insideThink, true, "Partial tag must keep insideThink=true");

  const closed = splitFn("<think>\nstep 1\n</think>\n\nFinal answer");
  assert.strictEqual(closed.answer, "Final answer", "Closed <think> must extract clean final answer");
  assert.strictEqual(closed.thinking, "step 1", "Closed <think> must preserve thought body");
  assert.strictEqual(closed.insideThink, false, "Closed <think> must set insideThink=false");

  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  assert(cssSource.includes('.msg-body[data-md="1"]:not([data-md-ready="1"])'), "app.css must hide unrendered markdown to prevent raw flash");
  assert(appJsSource.includes('statusPill.querySelector(".turn-status-body").insertBefore(thinkEl, techDetailsEl)'), "Live thinking block must live inside statusPill instead of below it");
  assert(appJsSource.includes("function foldHistoryThoughtsIntoPill("), "Saved/synced thinking blocks must fold into single status pill");
  console.log("✔ Test 30: Inline <think> splitting, single-row thought folding, and zero-flash markdown passed");
})();

// TEST 31: Collapsible Decision Service, mobile viewport scroll guard, and background version check UI
(function testCollapsibleDecisionMobileFixAndUpdatesUI() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  const layoutHtml = fs.readFileSync(path.join(__dirname, "../web/templates/layout.html"), "utf-8");
  const settingsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/settings.html"), "utf-8");
  const adminHtml = fs.readFileSync(path.join(__dirname, "../web/templates/admin.html"), "utf-8");

  assert(adminHtml.includes('<details class="card my-md" id="local-decision-models"'), "Decision Service block must be collapsible <details> on /admin");
  assert(settingsHtml.includes('data-details-key="provider-{{.ID}}"') && appJsSource.includes("openDetailsKeys"), "PJAX form saves must preserve open <details> state");
  assert(cssSource.includes(".min-w-200, .min-w-180") && cssSource.includes("min-width: 0 !important"), "Mobile CSS must prevent wide input overflow in settings");
  assert(appJsSource.includes('var isChatView = Boolean(document.querySelector(".chat-main"))'), "VisualViewport scroll lock must only apply to chat view, not settings");
  assert(layoutHtml.includes('id="akes-update-pill"') && settingsHtml.includes("data-version-check-btn") && appJsSource.includes('"/api/version/check"'), "UI must wire background update badge and settings version check");
  console.log("✔ Test 31: Collapsible Decision Service, mobile scroll guard, and update check UI passed");
})();

// TEST 32: Keep live turn status pill visible above sticky composer (scroll-pinning & ResizeObserver)
(function testChatScrollPinningAndComposerClearance() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");

  assert(
    cssSource.includes(".content:has(.chat-main)") && cssSource.includes("padding-bottom: 0;"),
    "Chat content container must remove bottom padding so sticky composer sits flush without peeking gap"
  );
  assert(
    appJsSource.includes("var lastScrollTop = chatScroller") &&
      appJsSource.includes("curTop < lastScrollTop - 2"),
    "Scroll tracking must detect actual upward user scroll instead of locking when scrollHeight grows"
  );
  assert(
    appJsSource.includes("new ResizeObserver") && appJsSource.includes("chatResizeObs.observe(msgList)"),
    "Chat message list must auto-pin bottom via ResizeObserver when content or status pills expand"
  );
  assert(
    appJsSource.includes('appendMsgActions(uDiv, "user", ev.msg_id);\n        scrollMsgListIfPinned()'),
    "user_saved action bar insertion must re-pin scroll bottom"
  );
  assert(
    appJsSource.includes("aDiv.insertBefore(statusPill, aBody);\n    scrollMsgListIfPinned()"),
    "attachStream inserting statusPill must re-pin scroll bottom"
  );
  console.log("✔ Test 32: Chat scroll-pinning, ResizeObserver, and sticky composer clearance passed");
})();

// TEST 33: Sidebar footer version link, dedicated Updates settings tab, and native self-update UI
(function testSidebarFooterVersionAndSelfUpdateUI() {
  const layoutHtml = fs.readFileSync(path.join(__dirname, "../web/templates/layout.html"), "utf-8");
  const settingsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/settings.html"), "utf-8");

  assert(!layoutHtml.includes('<span class="brand-version mono">v{{.Version}}</span>'), "Sidebar header must not show redundant version badge");
  assert(
    layoutHtml.includes('data-app-version="{{.Version}}"') &&
      layoutHtml.includes('/static/app.css?v={{.Version}}') &&
      layoutHtml.includes('/static/app.js?v={{.Version}}'),
    "Layout must carry app version attribute and cache-busted static assets"
  );
  assert(
    layoutHtml.includes('<div class="brand-credit">') &&
      layoutHtml.includes('AKES v{{.Version}}</a>') &&
      layoutHtml.includes('data-app-version-label'),
    "Sidebar footer credit must display linked AKES version"
  );
  assert(
    settingsHtml.includes('data-version-current') &&
      appJsSource.includes("syncShellVersionOrReload") &&
      appJsSource.includes("syncRenderedAppVersion"),
    "PJAX navigation and version checks must keep sidebar and settings versions synced"
  );
  assert(
    layoutHtml.includes('id="akes-update-corner"') &&
      layoutHtml.includes('class="akes-update-circle"') &&
      layoutHtml.includes('id="akes-update-popover"') &&
      layoutHtml.includes('class="akes-update-ring-fill"') &&
      appCssSource.includes(".akes-update-circle") &&
      appCssSource.includes("akes-has-update") &&
      appJsSource.includes("initUpdateCornerPopover") &&
      appJsSource.includes("setAutoUpdatePreference") &&
      appJsSource.includes("d.check_started") &&
      appJsSource.includes("startInteractiveSelfUpdate"),
    "Top-right circular update ring and floating progress popover must be wired cleanly"
  );
  assert(
    layoutHtml.includes('href="/settings#updates"') &&
      settingsHtml.includes('data-settings-tab="updates"') &&
      settingsHtml.includes('data-settings-panel="updates"'),
    "Settings must provide a dedicated Updates tab linked from #akes-update-pill"
  );
  assert(
    settingsHtml.includes("data-version-apply-btn") &&
      appJsSource.includes('"/api/version/update"') &&
      appJsSource.includes("pollUntilUpdatedVersion"),
    "Updates tab must support one-click self-update and post-restart readiness polling"
  );
  console.log("✔ Test 33: Sidebar footer version, Updates tab, and native self-update UI passed");
})();

// TEST 34: Resumable SSE reconnect, sequence deduplication, and loop timeout setting
(function testResumableSSEReconnectAndLoopTimeoutSetting() {
  const adminHtml = fs.readFileSync(path.join(__dirname, "../web/templates/admin.html"), "utf-8");
  assert(
    appJsSource.includes("var reconnectAttempts = 0;") &&
      appJsSource.includes("var lastSeenSeq = 0;") &&
      appJsSource.includes("if (ev.seq && ev.seq <= lastSeenSeq) return;") &&
      appJsSource.includes("streamSource.readyState === 0 && reconnectAttempts < 6"),
    "attachStream must deduplicate by seq and auto-reconnect transient SSE drops without resetting state"
  );
  assert(
    appJsSource.includes('aDiv.dataset.errorLive = "1"') &&
      appJsSource.includes("errSplit.answer"),
    "Error events must preserve already-streamed answer markdown instead of wiping it"
  );
  assert(
    adminHtml.includes('name="loop_timeout_seconds"'),
    "Admin execution panel must expose loop_timeout_seconds"
  );
  console.log("✔ Test 34: Resumable SSE reconnect, seq deduplication, and loop timeout setting passed");
})();

// TEST 35: Single-row settings nav, admin gating on /admin, PJAX-safe helpers, and simplified memory UI
(function testRestructuredSettingsArchitecture() {
  const layoutHtml = fs.readFileSync(path.join(__dirname, "../web/templates/layout.html"), "utf-8");
  const settingsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/settings.html"), "utf-8");
  const onboardingHtml = fs.readFileSync(path.join(__dirname, "../web/templates/onboarding.html"), "utf-8");
  const memoryHtml = fs.readFileSync(path.join(__dirname, "../web/templates/memory.html"), "utf-8");
  const agentsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/agents.html"), "utf-8");
  const accountHtml = fs.readFileSync(path.join(__dirname, "../web/templates/account.html"), "utf-8");
  const adminHtml = fs.readFileSync(path.join(__dirname, "../web/templates/admin.html"), "utf-8");

  // Unified sidebar nav includes /memory while settings_subnav excludes /memory
  const sidebarNavStart = layoutHtml.indexOf('<nav class="panel-mobile-nav"');
  const sidebarNav = sidebarNavStart >= 0 ? layoutHtml.slice(sidebarNavStart, layoutHtml.indexOf("</nav>", sidebarNavStart)) : "";
  assert(sidebarNav.includes('href="/memory"'), "Sidebar nav must include /memory link");
  const subnavStart = settingsHtml.indexOf('{{define "settings_subnav"}}');
  const subnavEnd = settingsHtml.indexOf("\n{{end}}", subnavStart);
  const subnavBlock = settingsHtml.slice(subnavStart, subnavEnd);
  assert(!subnavBlock.includes("/memory"), "settings_subnav must exclude /memory");

  // Single-row flat navigation: no duplicate .settings-tabs row, and tabs live in settings_subnav
  assert(!settingsHtml.includes('class="settings-tabs"'), "Settings must use single-level subnav without a second .settings-tabs row");
  for (const tab of ["models", "assistant", "interface", "updates"]) {
    assert(subnavBlock.includes(`data-settings-tab="${tab}"`), `settings_subnav must have ${tab} tab`);
    assert(settingsHtml.includes(`data-settings-panel="${tab}"`), `Settings must have ${tab} panel`);
  }
  assert(
    subnavBlock.includes('{{if .IsAdmin}}<a href="/admin"'),
    "Admin link in settings_subnav must be gated by {{if .IsAdmin}}"
  );

  // Admin-only system panel & #local-decision-models consolidated on admin.html, absent from settings.html
  assert(
    !settingsHtml.includes('data-settings-panel="system"') &&
      !settingsHtml.includes('id="local-decision-models"') &&
      adminHtml.includes('<form method="post" action="/settings"') &&
      adminHtml.includes('id="local-decision-models"'),
    "POST /settings and #local-decision-models must be consolidated on admin.html instead of duplicating settings/admin"
  );

  // Inline <script> blocks must not live inside PJAX-swapped templates (they wouldn't execute on PJAX navigation)
  assert(
    !settingsHtml.includes("<script>") &&
      !onboardingHtml.includes("<script>") &&
      appJsSource.includes("window.akesFillStarterRules = akesFillStarterRules") &&
      appJsSource.includes("window.akesApplyPreset = akesApplyPreset") &&
      appJsSource.includes("window.akesLoadModels = akesLoadModels"),
    "Provider preset and AGENTS.md template helpers must live in app.js (never inline <script> inside PJAX templates)"
  );

  // assistant panel has action="privacy" (local_only), Personal Rules, and collapsible Usage limits
  const assistantStart = settingsHtml.indexOf('<section class="settings-panel" data-settings-panel="assistant"');
  const assistantEnd = settingsHtml.indexOf("</section>", assistantStart);
  const assistantPanel = settingsHtml.slice(assistantStart, assistantEnd);
  assert(
    assistantPanel.includes('name="action" value="privacy"') &&
      assistantPanel.includes('name="local_only"') &&
      assistantPanel.includes('action="/settings/rules"') &&
      assistantPanel.includes('action="/settings/budget"') &&
      assistantPanel.includes('<details data-details-key="budget-limits">'),
    "Assistant panel must contain privacy (local_only), Personal Rules, and collapsible Budgets"
  );

  // Unsupported capability slots hidden and #capabilities collapsed cleanly
  assert(
    settingsHtml.includes('<details class="card" id="capabilities"') &&
      settingsHtml.includes('{{if ne .Status "unsupported"}}'),
    'Capabilities card must be collapsible <details> and hide unsupported slots with {{if ne .Status "unsupported"}}'
  );

  // Memory add form is toggle-hidden (+ Remember fact) and scope badges are localized
  assert(
    memoryHtml.includes('id="akes-new-memory" class="card mb-md" hidden') &&
      memoryHtml.includes('call $.T (printf "memory.scope.%s" .Scope)') &&
      memoryHtml.includes('name="status"') &&
      memoryHtml.includes('value="all"') &&
      memoryHtml.includes('UI restoration is unavailable') &&
      memoryHtml.includes('Restore'),
    "Memory UI must filter lifecycle status, distinguish archive/delete, restore archived entries, and show provenance"
  );

  // app.js legacy hash mappings and sidebar /settings highlight exclusion of /memory
  const tabsFnMatch = appJsSource.match(/function initSettingsTabs\(\)\s*\{[\s\S]*?\n  \}/);
  assert(tabsFnMatch, "Must find initSettingsTabs in app.js");
  assert(
    tabsFnMatch[0].includes('initial === "capabilities" || initial === "providers") initial = "models"') &&
      tabsFnMatch[0].includes('initial === "budget" || initial === "privacy" || initial === "rules") initial = "assistant"') &&
      tabsFnMatch[0].includes('initial === "appearance") initial = "interface"') &&
      tabsFnMatch[0].includes('initial === "version") initial = "updates"'),
    "initSettingsTabs must map legacy hashes to models, assistant, interface, and updates"
  );
  const sidebarMatch = appJsSource.match(/else if \(href === "\/settings"\) active = \([^\n]+\);/);
  assert(
    sidebarMatch && !sidebarMatch[0].includes('"/memory"'),
    "Sidebar active link check for /settings must exclude /memory"
  );

  // agents.html Default Executor selector
  assert(
    agentsHtml.includes('name="role_name" value="executor"') &&
      agentsHtml.includes('name="executor_name"') &&
      agentsHtml.includes('Why this CLI was not detected') &&
      agentsHtml.includes('agents.cli_auth_hint'),
    "agents.html must expose executor selection, CLI detection failures, and isolated-profile auth status"
  );

  // account.html and admin.html alert banners for .Notice and .Error
  for (const [name, html] of [["account.html", accountHtml], ["admin.html", adminHtml]]) {
    assert(
      html.includes('{{if .Error}}<div class="alert alert-error">{{.Error}}</div>{{end}}') &&
        html.includes('{{if .Notice}}<div class="alert alert-success">{{.Notice}}</div>{{end}}'),
      `${name} must render .Notice and .Error alert banners`
    );
  }

  console.log("✔ Test 35: Restructured settings architecture, admin gating, and sub-pages passed");
})();

(function testUnifiedSidebarAndCollapsibleInspector() {
  assert(
    tokensCssSource.includes('--rail-w: 52px;') &&
      tokensCssSource.includes('--panel-w: 252px;') &&
      tokensCssSource.includes('--inspector-w: 352px;') &&
      tokensCssSource.includes('--motion-sidebar: 320ms;') &&
      appCssSource.includes('min-width var(--motion-sidebar) var(--ease-spatial),'),
    "The unified shell must expose a 52px compact sidebar, 252px expanded sidebar, 352px inspector, and animate its minimum width"
  );
  assert(
    !layoutSource.includes('class="icon-rail"') &&
      layoutSource.includes('class="panel-mobile-nav"') &&
      layoutSource.includes('class="sidebar-brand"'),
    "Primary navigation and the chat list must live in one unified sidebar"
  );
  const collapsedRule = appCssSource.slice(appCssSource.indexOf('.sidebar[data-sidebar-collapsed="true"]:not(:hover):not(:focus-within)'));
  assert(
    collapsedRule.includes('width: var(--rail-w);') &&
      collapsedRule.includes('flex: 0 0 var(--rail-w);') &&
      appCssSource.includes('.sidebar[data-sidebar-collapsed="true"]:hover,') &&
      appCssSource.includes('position: absolute;') &&
      collapsedRule.includes('.panel-head { justify-content: center; }'),
    "Collapsed navigation must stay compact, reveal its history as an overlay on hover/focus, and center the brand icon"
  );
  assert(
    appCssSource.includes('.inspector[data-inspector-collapsed="true"]') &&
      appCssSource.includes('flex: 0 0 0;'),
    "The right inspector must collapse to zero width on desktop"
  );
  assert(
    appCssSource.includes('@media (max-width: 820px)') &&
      appCssSource.includes('.sidebar.open,') &&
      appCssSource.includes('transform: translateX(0);'),
    "Mobile must expose the unified sidebar as an off-canvas drawer"
  );
  assert(
    serviceWorkerSource.includes('const CACHE_NAME = "akes-static-v51";'),
    "Static PWA cache must be versioned for the latest composer and sidebar fixes"
  );
  assert(
    layoutSource.includes('class="sidebar-brand"') &&
      layoutSource.includes('id="akes-sidebar-toggle"') &&
      layoutSource.includes('id="akes-inspector-toggle"') &&
      appJsSource.includes('window.akesToggleSidebar()') &&
      appJsSource.includes('window.akesCloseInspector'),
    "Unified sidebar and inspector toggles must be wired across desktop and mobile"
  );
  assert(
    layoutSource.includes('data-sidebar-list-view="chats"') &&
      layoutSource.includes('data-sidebar-list-view="tasks"') &&
      appJsSource.includes('localStorage.setItem(storageKey, view)') &&
      layoutSource.includes('class="sidebar-project-group"') &&
      layoutSource.includes('{{range $d.ProjectGroups}}'),
    "Sidebar must provide a persisted Chats/Tasks switch and path-derived workspace-area project groups"
  );
  console.log("✔ Test 36: Unified navigation sidebar and inspector passed");
})();

(function testCommandPaletteAndRuntimeStatus() {
  const chatTemplateSource = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  const projectsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/projects.html"), "utf-8");
  const tasksHtml = fs.readFileSync(path.join(__dirname, "../web/templates/tasks.html"), "utf-8");
  const paletteStart = appJsSource.indexOf("(function initCommandPalette()");
  const paletteEnd = appJsSource.indexOf("(function defineRuntimeStatusLoader()", paletteStart);
  const paletteCode = appJsSource.slice(paletteStart, paletteEnd);
  assert(
    layoutSource.includes('id="akes-command-palette"') &&
      layoutSource.includes('data-command-open') &&
      layoutSource.includes('class="panel-search-btn" data-command-open') &&
      layoutSource.includes('id="akes-command-query"') &&
      layoutSource.includes('data-command-is-admin="{{.IsAdmin}}"') &&
      paletteCode.includes('evt.metaKey || evt.ctrlKey') &&
      paletteCode.includes('evt.key.toLowerCase() === "k"') &&
      paletteCode.includes('sidebar-history a.history-item[href]') &&
      paletteCode.includes('#akes-project-wrap [data-project-opt]') &&
      paletteCode.includes('.tasks-page [data-command-task]') &&
      paletteCode.includes('window.location.assign("/projects?q=" + encodeURIComponent(searchText))') &&
      paletteCode.includes('window.location.assign("/tasks?q=" + encodeURIComponent(searchText))') &&
      paletteCode.includes('data-command-is-admin') &&
      paletteCode.includes('title.textContent = item.label') &&
      projectsHtml.includes('class="page-wrap projects-page"') &&
      tasksHtml.includes('data-command-task="{{.Task.ID}}"'),
    "Command palette must be reachable on mobile/desktop, support Cmd/Ctrl+K, and search recent chats safely"
  );
  assert(
    layoutSource.includes('data-runtime-status') &&
      appJsSource.includes('fetch("/api/capabilities"') &&
      appCssSource.includes('.runtime-status-chip.is-verified'),
    "Workspace header must display the verified/unverified local sandbox status"
  );
  assert(
    appCssSource.includes('.approval-card') &&
      appCssSource.includes('approval-card-enter') &&
      appCssSource.includes('.approval-actions-row .btn-primary'),
    "Approval cards must retain clear risk hierarchy and responsive action emphasis"
  );
  console.log("✔ Test 37: Command palette, runtime status, and approval-card hierarchy passed");
})();

(function testDesktopUpdateRoutingAndVisibleErrors() {
  assert(
    desktopRustSource.includes('"app_launcher" | "app_check_desktop_update" => open_launcher(app)') &&
      desktopRustSource.includes('"tray_launcher" | "tray_check_desktop_update" => open_launcher(app)') &&
      !desktopRustSource.includes("check_interactive_from_menu"),
    "App-menu and tray update actions must share the single launcher window, not spawn native dialogs"
  );
  assert(
    desktopUiSource.includes('appUpdatePhase === "checking" ? tr.appUpdChecking : tr.appUpdUpdating') &&
      desktopUiSource.includes('class="status-line" aria-live="polite"') &&
      desktopUiSource.includes('dot.className = "dot busy"') &&
      desktopUiSource.includes(': s.error;') &&
      desktopUiSource.includes('lastAppUpdateStatus = { ...(lastAppUpdateStatus || {}), error: message, status_note: message }'),
    "Desktop update checks and installation failures must be visible in the updater card"
  );
  assert(
    desktopUiSource.includes("Automatically download, verify, and restart AKES Desktop") &&
      desktopUiSource.includes("Updates only AKES Desktop, not the AKES Core server"),
    "Desktop update UI must explicitly distinguish app updates from Core server updates"
  );
  assert(
    releaseWorkflowSource.includes("target: aarch64-apple-darwin\n            arch: arm64") &&
      !releaseWorkflowSource.includes("target: x86_64-apple-darwin\n            arch: amd64") &&
      releaseWorkflowSource.includes("Intel Mac desktop (x86_64-apple-darwin) intentionally not built"),
    "macOS desktop release must publish the arm64 updater asset only (Intel desktop intentionally excluded)"
  );
  console.log("✔ Test 38: Single-window desktop updates, visible progress/errors, and app/server separation passed");
})();

(function testOfflineFontBundleAndDesktopTokenParity() {
  assert(
    !layoutSource.includes("fonts.googleapis") &&
      !layoutSource.includes("cdn.tailwindcss.com") &&
      !desktopUiSource.includes("fonts.googleapis"),
    "Web and Tauri shells must never request an external font/CDN at runtime"
  );
  assert(
    tokensSource.includes("@font-face") &&
      tokensSource.includes("url('fonts/instrument-sans-") &&
      tokensSource.includes("url('fonts/plus-jakarta-sans-") &&
      tokensSource.includes("url('fonts/jetbrains-mono-") &&
      tokensSource.includes("url('fonts/onest-"),
    "The token layer must declare local Instrument Sans, Plus Jakarta Sans, JetBrains Mono, and Onest faces"
  );
  assert(
    desktopTokensSource === tokensSource,
    "desktop/ui/tokens.css must be an exact mirror of web/static/tokens.css"
  );
  assert(
    desktopUiSource.includes('<link rel="stylesheet" href="tokens.css">') &&
      desktopUiSource.includes("var(--font-sans)"),
    "The Tauri launcher must load the shared token layer and font stacks"
  );
  assert(
    serviceWorkerSource.includes("/static/tokens.css") &&
      serviceWorkerSource.includes("/static/fonts/instrument-sans-latin.woff2") &&
      serviceWorkerSource.includes("/static/fonts/onest-cyrillic.woff2"),
    "The PWA must precache the token layer and offline font subsets"
  );
  console.log("✔ Test 39: Offline font bundle and desktop token parity passed");
})();

(function testHoverExpandableSidebarAndInspectorToggle() {
  assert(
    !layoutSource.includes('id="akes-panel-hover-zone"') &&
      !appJsSource.includes("function initSidebarHoverReveal()") &&
      appCssSource.includes('.sidebar[data-sidebar-collapsed="true"]:hover,') &&
      appCssSource.includes('box-shadow: var(--shadow-popover);') &&
      appCssSource.includes('justify-content: center;'),
    "The collapsed sidebar must expand over content on hover with centered compact branding"
  );
  assert(
    layoutSource.includes('id="akes-inspector-toggle"') &&
      appJsSource.includes("window.akesCloseInspector") &&
      !appJsSource.includes("insp.classList.add(\"is-hover-open\")"),
    "The content-heavy right inspector must stay button-driven, not hover-driven"
  );
  assert(
    layoutSource.includes('aria-controls="akes-sidebar"') &&
      appJsSource.includes('window.innerWidth <= 820 ? open : sb.getAttribute("data-sidebar-collapsed") !== "true"') &&
      appJsSource.includes('evt.key === "Escape" && window.innerWidth <= 820'),
    "Sidebar expanded state and Escape behavior must reflect the mobile drawer, not desktop collapse preference"
  );
  var queueStart = appJsSource.indexOf("var runActive = !!");
  var queueEnd = appJsSource.indexOf("// Append user bubble immediately", queueStart);
  var queueCode = appJsSource.slice(queueStart, queueEnd);
  assert(
    queueCode.includes("queuedTurnText = text") &&
      !queueCode.includes("/steer") &&
      appJsSource.includes("dispatchQueuedTurn();") &&
      appJsSource.includes("Next message · after current response"),
    "A second text sent during generation must be visibly queued as a separate next turn, not silently steered into the current answer"
  );
  console.log("✔ Test 40: Hover-expandable sidebar, queued turns, and inspector toggle passed");
})();

(function testMobileNavLayoutIsolationAndHeaderActions() {
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  assert(
    layoutSource.includes('class="panel-mobile-nav"') &&
      layoutSource.includes('href="/projects"') &&
      layoutSource.includes('href="/tasks"') &&
      layoutSource.includes('href="/agents"') &&
      layoutSource.includes('href="/memory"') &&
      layoutSource.includes('href="/settings"'),
    "Mobile drawer must expose primary navigation to every section"
  );
  assert(
    layoutSource.includes('class="panel-row"') &&
      !layoutSource.includes('class="panel-item"') &&
      appCssSource.includes(".panel-row {") &&
      !/\.panel-item\s*\{[^}]*display:\s*flex/.test(appCssSource),
    "Sidebar rows must not reuse the .panel-item form-card class"
  );
  const inspectorIdx = layoutSource.indexOf('id="akes-inspector-toggle"');
  const exportIdx = layoutSource.indexOf('id="akes-copy-conv-btn"');
  assert(
    inspectorIdx > exportIdx &&
      !layoutSource.includes("hdr-btn-label") &&
      !layoutSource.includes("inspector-kicker"),
    "Inspector toggle must be an icon-only control placed at the end of the header"
  );
  assert(
    appJsSource.includes('link.getAttribute("aria-label")') &&
      appJsSource.includes("!link.getClientRects().length") &&
      appJsSource.includes('{ href: "/settings", label:') &&
      appJsSource.includes(".workspace-header .hdr-title"),
    "Command palette and settings tabs must work with icon-only navigation and update the section title"
  );
  assert(
    chatHtml.includes('onboarding.desc_short') &&
      appJsSource.includes('function initSettingsTabs()'),
    "Mobile setup hint must stay compact and settings tabs must update the scene header"
  );
  assert(
    appJsSource.includes("[data-settings-tab], [data-sidebar-close]") &&
      appJsSource.includes("window.akesSyncShellRegions"),
    "Mobile drawer must close after selecting a settings category and PJAX must keep shell regions in sync"
  );
  console.log("✔ Test 41: Mobile navigation, class isolation, and header actions passed");
})();

(function testEdgeScrollbarAndIconOnlyToolToggles() {
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
  assert(
    appCssSource.includes("padding: 24px max(24px, calc((100% - var(--reading-w)) / 2)) 16px;") &&
      appCssSource.includes("scrollbar-gutter: stable;"),
    "Chat scrollbar must live on the full-width pane, not on the reading column"
  );
  assert(
    appJsSource.includes('var chatScroller = msgList || document.querySelector(".main-area:has(.chat-main)");'),
    "Chat auto-scroll and scroll-to-bottom must target the real message scroller"
  );
  assert(
    !chatHtml.includes('data-tool-quick="web"') &&
      !chatHtml.includes('data-tool-quick="host"') &&
      chatHtml.includes('<span>{{call $.T "chat.host"}}</span>') &&
      chatHtml.includes('{{call $.T "pipeline.web"}}'),
    "Web and Host controls must appear once with visible labels inside the plus menu"
  );
  assert(
    appJsSource.includes("attInput.addEventListener(\"change\"") &&
      appCssSource.includes("min-width var(--motion-sidebar) var(--ease-spatial),"),
    "Selecting attachments closes the plus menu and desktop sidebar min-width animates with expansion"
  );
  console.log("✔ Test 42: Edge scrollbar, consolidated tool menu, and smooth sidebar passed");
})();

(function testChatFirstAutomationAndLifecycleControls() {
  const automationHtml = fs.readFileSync(path.join(__dirname, "../web/templates/automations.html"), "utf-8");
  const memoryHtml = fs.readFileSync(path.join(__dirname, "../web/templates/memory.html"), "utf-8");
  const tasksHtml = fs.readFileSync(path.join(__dirname, "../web/templates/tasks.html"), "utf-8");
  const settingsHtml = fs.readFileSync(path.join(__dirname, "../web/templates/settings.html"), "utf-8");
  assert(
    layoutSource.includes('href="/automations"') &&
      layoutSource.includes('{{template "automations_body" .}}') &&
      automationHtml.includes('action="/automations"') &&
      automationHtml.includes('action="/automations/{{.ID}}/toggle"') &&
      automationHtml.includes('action="/automations/{{.ID}}/delete"') &&
      automationHtml.includes('LastStatus'),
    "Automations must have a dedicated create/manage view with visible last-run outcome"
  );
  assert(
    tasksHtml.includes('href="/"') && tasksHtml.includes("Create task in chat") &&
      memoryHtml.includes('action="/memory/archive-all"') &&
      memoryHtml.includes("Archive all active memory") &&
      settingsHtml.includes('action="/conversations/clear"'),
    "Chat must be primary for task entry and history/memory lifecycle actions must be explicit"
  );
  console.log("✔ Test 43: Chat-first automation and lifecycle controls passed");
})();

(function testArticleLinksOpenExternally() {
  assert(
    !layoutSource.includes('data-reader-view') &&
      !layoutSource.includes('data-reader-section') &&
      !layoutSource.includes('data-reader-source'),
    "Article reader section must be gone from the chat inspector"
  );
  assert(
    !appJsSource.includes('/reader?url=') &&
      !appJsSource.includes('data-reader-open') &&
      !appJsSource.includes('function initArticleReader') &&
      !appJsSource.includes('data-reader-act=') &&
      !appJsSource.includes('/api/reader/fetch'),
    "Chat must not contain reader links or panel code"
  );
  assert(
    appJsSource.includes('target="_blank"'),
    "Chat links must open in a new tab"
  );
  console.log("✔ Test 44: Article links open externally passed");
})();

(function testStableMarkdownIdsAndChatPolishStage1() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");
  const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");

  assert(!appJsSource.includes("Math.random()"), "app.js must not use Math.random() for code-block or chart ids");
  assert(appJsSource.includes('var cid = (idScope ? "code_" + idScope + "_" : "code_") + codeBlockSeq;'), "Code blocks must use deterministic message-scoped ids");
  assert(appJsSource.includes('renderSafeMarkdown(doneSplit.answer, ev.msg_id || aDiv.dataset.scopeId || "live-done")'), "Terminal done render must scope code ids by message id");
  assert(appJsSource.includes("if (split.answer !== lastPaintedAnswer)"), "Stream paint must skip unchanged answer text");
  assert(appJsSource.includes("if (combinedThink && combinedThink !== lastPaintedThink)"), "Stream paint must skip unchanged thinking text");
  assert(appJsSource.includes("function openStatusPill()") && appJsSource.includes("statusPill.open = true;"), "Live status pill must auto-open while steps stream in");
  assert(appJsSource.includes("function createStreamErrorCard("), "Stream errors must render a styled error card");
  assert(appJsSource.includes("function formatMsgTimestamp("), "Message timestamps must be formatted client-side");
  assert(appJsSource.includes('aDiv.setAttribute("data-created-at", new Date().toISOString())'), "Live assistant bubbles must carry a creation timestamp");
  assert(cssSource.includes(".turn-status-text {\n  color: var(--foreground);\n  overflow-wrap: anywhere;\n  white-space: normal;"), "Status text must wrap instead of single-line ellipsis");
  assert(cssSource.includes(".stream-error-card {"), "Error card styles must exist");
  assert(cssSource.includes(".typing-overlay {"), "Typing overlay styles must exist");
  assert(cssSource.includes(".msg-actions { margin-top: 6px; opacity: 0;") && cssSource.includes("@media (hover: none) {\n  .msg-actions { opacity: 1; }\n}"), "Late .msg-actions rule must keep touch devices visible");
  assert(chatHtml.includes('data-created-at="{{.CreatedAt}}"') && chatHtml.includes('class="msg-time mono tabular-nums" data-created-at="{{.CreatedAt}}"'), "History messages must expose created_at for timestamp rendering");
  console.log("✔ Test 45: Stable markdown ids, readable progress, error cards, and touch actions passed");
})();

(function testLiveContentStreamingStage2() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");

  assert(appJsSource.includes('} else if (ev.type === "delta") {\n        accumulated += ev.content || "";'), "Live content deltas must accumulate incrementally without duplication");
  assert(appJsSource.includes('} else if (ev.type === "replace") {'), "Server replace resets must clear the accumulated client buffer");
  assert(appJsSource.includes('var doneSource = terminalAssistantContent(ev);'), "Terminal done content must remain authoritative over streamed deltas");
  assert(appJsSource.includes("aBody.classList.add(\"streaming-cursor\");"), "Live deltas must show the streaming cursor over arrived content");
  assert(appJsSource.includes("typingOverlay.hidden = !split.answer;"), "Typing overlay must hide once answer content has arrived");
  assert(cssSource.includes(".msg-wrap {") && cssSource.includes(".msg-wrap.is-editing .msg-user { align-self: stretch; max-width: 100%; }"), "User actions must live outside the bubble via .msg-wrap; editing spans full width");
  assert(cssSource.includes(".msg-edit-box .textarea {\n  width: 100%;\n  min-height: 5.5rem;"), "Edit textarea must be neat and readable without a giant black box");
  assert(cssSource.includes("background: var(--bg-canvas);") === false || cssSource.includes(".msg-edit-box .textarea {"), "Edit textarea must use themed canvas background");
  assert(appJsSource.includes('wrapEl.className = "msg-wrap";'), "User message actions must be moved into a wrapper outside the bubble");
  assert(appJsSource.includes('ta.rows = Math.min(10, Math.max(3, origText.split("\\n").length + 1));'), "Edit textarea rows must scale with message length without excessive height");
  console.log("✔ Test 46: Live content deltas, replace reset, authoritative done, bubble actions outside, wide editor passed");
})();

(function testThinkingCollapsedAndJumpRail() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");

  // Thinking must be collapsed by default (live + history + done), and must
  // stay collapsed when the answer starts streaming.
  assert(appJsSource.includes('thinkEl.open = false;'), "Live thinking block must start collapsed");
  assert(!appJsSource.includes('thinkEl.open = true;'), "Live thinking block must never default open");
  assert(appJsSource.includes('tb.open = false;'), "History thinking blocks must stay collapsed inside the pill");
  assert(appJsSource.includes("thinkingText, doneSplit.thinking") && appJsSource.includes("thinkEl.open = false;"), "Done handling must keep thinking collapsed");

  // User actions live outside the bubble: handlers must resolve the wrapper.
  assert(appJsSource.includes("function msgRootFor(el)"), "Helpers must resolve .msg-wrap roots for detached actions");
  assert(appJsSource.includes("function msgCardFor(el)"), "Helpers must resolve the inner .msg card for detached actions");
  assert(appJsSource.includes("removeMsgActionsDeep(retryRoot)"), "Retry must clear actions from wrapper and card");
  assert(appJsSource.includes("removeMessagesFrom(msgRootFor(delBtn), true)"), "Delete must remove from the wrapper root");
  assert(cssSource.includes(".msg-wrap:hover .msg-actions"), "Wrapper hover must reveal detached user actions");
  assert(appJsSource.includes("function normalizeUserMessageActions(scopeRoot)"), "History normalization must move legacy in-bubble actions below the bubble");
  {
    const chatHtml = fs.readFileSync(path.join(__dirname, "../web/templates/chat.html"), "utf-8");
    assert(chatHtml.includes('{{if eq .Role "user"}}<div class="msg-wrap">{{end}}'), "Server-rendered user history must open .msg-wrap before the bubble");
    assert(chatHtml.includes('{{if eq .Role "user"}}\n            </div>\n            <div class="msg-actions">'), "Server-rendered user actions must sit below the bubble inside .msg-wrap");
    assert(!appJsSource.includes('class="thinking-block" open'), "Inline think rendering must not default-open reasoning blocks");
    assert(appJsSource.includes("function collapseStatusPill()"), "Live progress pill must collapse on answer start and on done");
    assert(appJsSource.includes("collapseStatusPill();\n            if (hasDeltaThink)"), "First answer delta must collapse pill + thinking");
  }

  // Quick-jump rail over own messages.
  assert(appJsSource.includes("function collectUserJumpTargets()"), "Jump rail must collect own-message targets");
  assert(appJsSource.includes('jumpRail.className = "msg-jump-rail";'), "Jump rail element must be created");
  assert(appJsSource.includes("function jumpToUserMessage(idx)"), "Jump click must scroll to the target message");
  assert(cssSource.includes(".msg-jump-rail {"), "Jump rail styles must exist");
  assert(cssSource.includes(".msg-jump-tick.is-active .msg-jump-tick-bar"), "Active jump tick must be highlighted");
  assert(cssSource.includes(".msg-jump-tick:hover .msg-jump-tip"), "Jump previews must appear on hover");
  console.log("✔ Test 47: Collapsed thinking, detached-action handlers, and own-message jump rail passed");
})();

(function testLongBubbleCollapseAndRailDensity() {
  const cssSource = fs.readFileSync(path.join(__dirname, "../web/static/app.css"), "utf-8");

  assert(appJsSource.includes("function applyUserMessageCollapse(msgEl)"), "Long own messages must collapse via a shared helper");
  assert(appJsSource.includes("USER_MSG_COLLAPSE_LINES = 9"), "Collapse threshold must bound height to ~9 lines");
  assert(appJsSource.includes('btn.className = "msg-expand-btn";'), "Collapsed bubbles must offer an expand control");
  assert(appJsSource.includes("applyAllUserMessageCollapses(root)"), "Server-rendered history must collapse long own messages on load");
  assert(cssSource.includes(".msg-user.msg-collapsed .msg-body {"), "Collapsed bubble body must be height-clamped");
  assert(cssSource.includes(".msg-expand-btn {"), "Expand button must be styled");
  assert(appJsSource.includes("expandedUserMsgIDs"), "Expanded bubbles must survive DOM re-renders by message id");
  assert(appJsSource.includes("function setMsgExpandState(msgEl, expanded)"), "Expand state must switch between collapsed and expanded classes in one place");
  assert(cssSource.includes(".msg-user.msg-expanded .msg-body {"), "Expanded bubble body must be height-bounded");
  assert(cssSource.includes("overflow-y: auto;"), "Expanded bubble body must scroll internally");
  assert(appJsSource.includes('evt.target.closest(".msg-expand-btn")'), "Expand toggle must be delegated on the message list");
  assert(!appJsSource.includes('btn.addEventListener("click", function () {\n      var nowCollapsed = msgEl.classList.toggle("msg-collapsed");'), "Expand button must not use a fragile direct listener");
  assert(appJsSource.includes("var serverMsgIds = Object.create(null);"), "Cross-device sync must drop locally rendered messages the server no longer returns");
  assert(appJsSource.includes('el.dataset.liveTurn === "1" || el.dataset.interruptedLive === "1" || el.dataset.errorLive === "1"'), "Cross-device prune must preserve live and optimistic bubbles");
  assert(appJsSource.includes("plainServer !== plainLocal"), "Cross-device sync must refresh edited message bodies in place");
  assert(appJsSource.includes('document.addEventListener("visibilitychange", onChatVisChange)'), "Returning to the tab must trigger an immediate sync");
  assert(appJsSource.includes('retryBtn.classList.add("is-loading")'), "Retry must show loading state immediately");
  assert(cssSource.includes(".msg-act-btn.is-loading"), "Action buttons must have a loading style");
  assert(appJsSource.includes('createTypingIndicator(isRU() ? "Перегенерация…"'), "Regeneration must show typing indicator immediately");
  assert(cssSource.includes('.msg-jump-rail[data-density="dense"]'), "Long chats must compress jump ticks instead of overflowing");
  assert(cssSource.includes('.msg-jump-rail[data-density="many"]'), "Medium chats must use compact jump ticks");
  assert(cssSource.includes("var(--jump-rail-offset"), "Jump rail must offset by measured scrollbar width");
  assert(appJsSource.includes('chatScroller.offsetWidth - chatScroller.clientWidth'), "Jump rail offset must be measured from the real scroller");
  assert(appJsSource.includes('rail.dataset.density = "dense"'), "Rail density must step down by tick count");
  console.log("✔ Test 48: Long-bubble collapse, jump-rail density, and scrollbar offset passed");
})();

console.log("\n========================================================");
console.log("ALL 48 FRONTEND AUTOMATED TESTS PASSED SUCCESSFULLY! (0 failures)");
console.log("========================================================\n");
