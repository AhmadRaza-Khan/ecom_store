// Sooquna admin service worker (specs-v2/44): installable app, offline
// fallback, and push notifications. It never caches the API or sign-in
// (/api, /admin/v1, /bff): stale order data must never look current.
const VERSION = "sooquna-admin-v1";
const SHELL = ["/offline.html", "/mark.png", "/icon-192.png"];

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(VERSION).then((c) => c.addAll(SHELL)));
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== VERSION).map((k) => caches.delete(k)))).then(() => self.clients.claim()),
  );
});

// The page asks to switch to a new version ("Reload").
self.addEventListener("message", (event) => {
  if (event.data === "skip-waiting") self.skipWaiting();
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== location.origin) return;
  if (/^\/(api|admin|bff|public)\//.test(url.pathname)) return; // the API and sign-in: never from a cache
  // Pages: always the network; offline, the fallback page.
  if (req.mode === "navigate") {
    event.respondWith(fetch(req).catch(() => caches.match("/offline.html")));
    return;
  }
  // Built assets have hashed names: cache first.
  if (url.pathname.startsWith("/assets/") || /\.(woff2?|png|svg|ico)$/.test(url.pathname)) {
    event.respondWith(
      caches.match(req).then((hit) => hit || fetch(req).then((res) => {
        if (res.ok) {
          const copy = res.clone();
          caches.open(VERSION).then((c) => c.put(req, copy));
        }
        return res;
      })),
    );
  }
});

self.addEventListener("push", (event) => {
  let p = {};
  try { p = event.data ? event.data.json() : {}; } catch { p = { title: event.data && event.data.text() }; }
  const title = p.title || "Sooquna";
  event.waitUntil(self.registration.showNotification(title, {
    body: p.body || "",
    icon: "/icon-192.png",
    badge: "/mark.png",
    tag: p.tag || undefined,
    renotify: !!p.tag,
    data: { link: p.link || "/" },
  }));
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const link = (event.notification.data && event.notification.data.link) || "/";
  const target = new URL(link, location.origin).href;
  event.waitUntil((async () => {
    const wins = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    for (const w of wins) {
      if (new URL(w.url).origin === location.origin) {
        await w.focus();
        if ("navigate" in w) return w.navigate(target);
        return;
      }
    }
    return self.clients.openWindow(target);
  })());
});
