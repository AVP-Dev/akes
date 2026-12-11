const CACHE_NAME = "akes-static-v42";
const STATIC_ASSETS = [
  "/static/tokens.css",
  "/static/app.css",
  "/static/app.js",
  "/static/chat-approvals.js",
  "/static/icon.svg",
  "/static/icon-mono.svg",
  "/static/icon-180.png",
  "/static/icon-192.png",
  "/static/icon-512.png",
  "/static/icon-1024.png",
  "/static/fonts/instrument-sans-latin.woff2",
  "/static/fonts/instrument-sans-latin-ext.woff2",
  "/static/fonts/plus-jakarta-sans-latin.woff2",
  "/static/fonts/plus-jakarta-sans-latin-ext.woff2",
  "/static/fonts/jetbrains-mono-latin.woff2",
  "/static/fonts/jetbrains-mono-latin-ext.woff2",
  "/static/fonts/jetbrains-mono-cyrillic.woff2",
  "/static/fonts/onest-latin.woff2",
  "/static/fonts/onest-latin-ext.woff2",
  "/static/fonts/onest-cyrillic.woff2",
  "/static/fonts/onest-cyrillic-ext.woff2",
  "/manifest.webmanifest"
];

const OFFLINE_HTML = `<!DOCTYPE html>
<html lang="ru">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover, interactive-widget=resizes-content">
  <meta name="theme-color" content="#111416">
  <title>AKES — Offline</title>
  <style>
    body { margin: 0; min-height: 100dvh; display: flex; align-items: center; justify-content: center;
      background: #111416; color: #E2E2E5; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; padding: max(1.5rem, env(safe-area-inset-top)) max(1.5rem, env(safe-area-inset-right)) max(1.5rem, env(safe-area-inset-bottom)) max(1.5rem, env(safe-area-inset-left)); }
    .box { max-width: 380px; width: 100%; background: #1E2022; border: 1px solid #41474E; border-radius: 14px; padding: 1.5rem; text-align: center; }
    h1 { font-size: 1.15rem; margin: 0 0 0.5rem; }
    p { font-size: 0.9rem; color: #C1C7CF; margin: 0 0 1rem; line-height: 1.5; }
    button { background: #9ECBF5; color: #003351; border: none; border-radius: 10px; min-height: 44px; padding: 0.6rem 1.2rem; font-size: 0.95rem; font-weight: 600; cursor: pointer; }
  </style>
</head>
<body>
  <div class="box">
    <h1>Нет подключения к AKES</h1>
    <p>Сервер недоступен или отсутствует интернет. Проверьте сеть и повторите попытку.</p>
    <button type="button" onclick="location.reload()">Повторить</button>
  </div>
</body>
</html>`;

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches.open(CACHE_NAME).then((cache) => cache.addAll(STATIC_ASSETS))
  );
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
    )
  );
  self.clients.claim();
});

// Never cache private conversations, attachments, or API responses.
self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;

  if (req.mode === "navigate") {
    event.respondWith(
      fetch(req).catch(() => new Response(OFFLINE_HTML, {
        status: 503,
        headers: { "Content-Type": "text/html; charset=utf-8" }
      }))
    );
    return;
  }

  if (url.pathname === "/static/app.js" || url.pathname === "/static/chat-approvals.js" || url.pathname === "/static/app.css" || url.pathname === "/static/tokens.css") {
    event.respondWith(
      caches.open(CACHE_NAME).then((cache) =>
        fetch(req).then((resp) => {
          if (resp && resp.ok) {
            cache.put(req, resp.clone());
          }
          return resp;
        }).catch(() => cache.match(req))
      )
    );
    return;
  }

  if (url.pathname.startsWith("/static/") || url.pathname === "/manifest.webmanifest") {
    event.respondWith(
      caches.open(CACHE_NAME).then((cache) =>
        cache.match(req).then((cached) => {
          const networkFetch = fetch(req).then((resp) => {
            if (resp && resp.ok) {
              cache.put(req, resp.clone());
            }
            return resp;
          }).catch(() => cached);
          return cached || networkFetch;
        })
      )
    );
  }
});
