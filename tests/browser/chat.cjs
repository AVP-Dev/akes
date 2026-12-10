const assert = require("node:assert/strict");
const { chromium } = require("playwright");

async function main() {
  const baseURL = process.env.AKES_BROWSER_URL;
  const browser = await chromium.launch({ executablePath: process.env.AKES_CHROMIUM_PATH });
  try {
    const context = await browser.newContext({ baseURL, serviceWorkers: "block" });
    await context.addCookies([{ name: "akes_session", value: process.env.AKES_BROWSER_SESSION, url: baseURL }]);
    const page = await context.newPage();
    page.setDefaultTimeout(12_000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));

    await page.goto("/?conv=" + process.env.AKES_BROWSER_CHAT);
    const message = "Browser smoke message";
    await page.locator("#akes-chat-input").fill(message);
    const post = page.waitForResponse(response => response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/conversations/" + process.env.AKES_BROWSER_CHAT + "/messages");
    await page.locator("#akes-send-btn").click();
    assert.equal((await post).status(), 202, "composer should send one asynchronous turn");

    const bubbles = page.locator(".msg-assistant .msg-body");
    await bubbles.getByText("Alpha", { exact: true }).waitFor();
    assert.equal((await page.request.post("/__browser/tail")).status(), 204);
    await bubbles.getByText("Alpha Beta", { exact: true }).waitFor();
    assert.equal((await page.request.post("/__browser/finish")).status(), 204);
    await page.locator('.msg-assistant[data-msg-id]:not([data-live-turn])').getByText("Alpha Beta", { exact: true }).waitFor();
    await page.reload();
    await bubbles.getByText("Alpha Beta", { exact: true }).waitFor();
    assert.equal(await bubbles.getByText("Alpha Beta", { exact: true }).count(), 1);
    assert.equal(await page.locator(".msg-user .msg-body").getByText(message, { exact: true }).count(), 1);
    console.log("Browser chat: submit, native SSE reconnect, replay deduplication, persisted reply.");

    await page.goto("/?conv=" + process.env.AKES_BROWSER_APPROVALS);
    const approve = page.locator('.approval-card[data-action-id="' + process.env.AKES_BROWSER_APPROVE_ID + '"]');
    const deny = page.locator('.approval-card[data-action-id="' + process.env.AKES_BROWSER_DENY_ID + '"]');
    const approved = page.waitForResponse(response => response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/terminal/actions/" + process.env.AKES_BROWSER_APPROVE_ID + "/approve");
    await approve.locator('[data-grant-mode="once"]').click();
    const approveResponse = await approved;
    assert.equal(approveResponse.status(), 200);
    assert.equal(approveResponse.request().postDataJSON().grant_mode, "once");
    assert.ok(approveResponse.request().headers()["x-csrf-token"]);
    await approve.locator(".approval-res-box").getByText("browser action executed", { exact: false }).waitFor();

    const rejected = page.waitForResponse(response => response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/terminal/actions/" + process.env.AKES_BROWSER_DENY_ID + "/reject");
    await deny.locator(".approval-btn-no").click();
    assert.equal((await rejected).status(), 200);
    await deny.locator(".approval-res-box").waitFor();
    assert.equal(await deny.locator(".approval-actions-row").count(), 0);
    await page.locator(".msg-assistant .msg-body").getByText("Alpha Beta", { exact: true }).waitFor();
    assert.deepEqual(errors, [], "the tested pages should not throw JavaScript errors");
    console.log("Browser approvals: approve once, execute only the approved action, reject the other action.");
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
