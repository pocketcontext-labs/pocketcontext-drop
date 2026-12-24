// Drop PWA Service Worker — minimal Web Push handler (no offline asset caching).
// Critical iOS Safari rule: every `push` event MUST call showNotification() so
// Apple Push Service does not revoke the subscription after 3 silent pushes.

self.addEventListener("install", () => {
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});

function sanitizeRelativeURL(raw) {
  if (typeof raw !== "string") return "/";
  const trimmed = raw.trim();
  if (!trimmed || !trimmed.startsWith("/") || trimmed.startsWith("//") || trimmed.length > 512) {
    return "/";
  }
  try {
    const resolved = new URL(trimmed, self.location.origin);
    if (resolved.origin !== self.location.origin) return "/";
    return resolved.pathname + resolved.search + resolved.hash;
  } catch {
    return "/";
  }
}

self.addEventListener("push", (event) => {
  let payload = {};
  if (event.data) {
    try {
      payload = event.data.json() || {};
    } catch {
      try {
        const text = event.data.text();
        if (text) payload = { body: text };
      } catch {
        payload = {};
      }
    }
  }
  const title =
    typeof payload.title === "string" && payload.title.trim()
      ? payload.title.trim().slice(0, 120)
      : "Drop";
  const body =
    typeof payload.body === "string" && payload.body.trim()
      ? payload.body.trim().slice(0, 300)
      : "You have a new notification in Drop.";
  const tag =
    typeof payload.tag === "string" && payload.tag.trim()
      ? payload.tag.trim().slice(0, 64)
      : undefined;
  const url = sanitizeRelativeURL(payload.url);

  const options = {
    body,
    icon: "/icon-192.png",
    badge: "/icon-192.png",
    data: { url },
  };
  if (tag) {
    options.tag = tag;
  }

  event.waitUntil(self.registration.showNotification(title, options));
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const relURL = sanitizeRelativeURL(event.notification?.data?.url);
  const target = new URL(relURL, self.location.origin);

  event.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then((windowClients) => {
      for (const client of windowClients) {
        let clientURL;
        try {
          clientURL = new URL(client.url);
          if (clientURL.origin !== self.location.origin) continue;
        } catch {
          continue;
        }
        const focusPromise =
          typeof client.focus === "function"
            ? client.focus().catch(() => {})
            : Promise.resolve();
        return focusPromise.then(() => {
          if (target.hash) {
            try {
              client.postMessage({ type: "drop-navigate", hash: target.hash, url: relURL });
            } catch {
              // Best effort; fallback navigate below handles cross-path links.
            }
          }
          const sameDocument =
            clientURL.pathname === target.pathname && clientURL.search === target.search;
          if (!sameDocument && typeof client.navigate === "function") {
            return client.navigate(target.href).catch(() => {});
          }
          return undefined;
        });
      }
      if (typeof self.clients.openWindow === "function") {
        return self.clients.openWindow(target.href);
      }
      return undefined;
    }),
  );
});
