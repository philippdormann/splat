/*
 * Splat service worker. Served from / with Service-Worker-Allowed: /.
 *
 * Only fingerprinted build assets under /assets/ are cached. Navigations
 * always hit the network and fall back to the precached offline.html;
 * API, auth and every other server path are left alone, so signed-in
 * responses are never stored on the device.
 *
 * The Go server replaces the release placeholder with the stamped build
 * version at serve time, which keys the asset cache to a single release.
 */
const RELEASE = __SPLAT_RELEASE__;
const CACHE = `splat-assets-${RELEASE}`;
const CACHE_PREFIX = "splat-assets-";
const OFFLINE_URL = "/offline.html";

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(CACHE)
      .then((cache) => cache.add(OFFLINE_URL))
      .catch(() => undefined)
      .then(() => self.skipWaiting()),
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(
          keys
            .filter((key) => key.startsWith(CACHE_PREFIX) && key !== CACHE)
            .map((key) => caches.delete(key)),
        ),
      )
      .then(() => self.clients.claim()),
  );
});

self.addEventListener("fetch", (event) => {
  const request = event.request;
  if (request.method !== "GET") return;

  const url = new URL(request.url);
  if (url.origin !== self.location.origin) return;

  // Never touch server endpoints: signed-in data and auth must always
  // come from the network and must never land in a device cache.
  if (/^\/(api|auth)(\/|$)/.test(url.pathname)) return;

  if (isFingerprintedAsset(url.pathname)) {
    event.respondWith(cacheFirst(request));
    return;
  }

  if (request.mode === "navigate") {
    event.respondWith(networkFirst(request));
  }
});

// Vite emits hashed names like index-BxYz_123.js. An unhashed file in
// /assets/ is a mistake, not something we want to pin forever.
function isFingerprintedAsset(pathname) {
  return pathname.startsWith("/assets/") && /-[A-Za-z0-9_-]{8,}\.[A-Za-z0-9]+$/.test(pathname);
}

async function cacheFirst(request) {
  const cached = await (await caches.open(CACHE)).match(request);
  if (cached) return cached;
  const response = await fetch(request);
  if (response.ok) {
    const cache = await caches.open(CACHE);
    await cache.put(request, response.clone());
  }
  return response;
}

async function networkFirst(request) {
  try {
    return await fetch(request);
  } catch {
    const cached = await (await caches.open(CACHE)).match(OFFLINE_URL);
    return (
      cached ||
      new Response("You're offline.", {
        status: 503,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      })
    );
  }
}
