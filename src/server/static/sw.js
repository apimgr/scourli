// Service Worker for Search PWA
// Per AI.md PART 16: PWA Support
//
// Every respondWith() branch MUST resolve to a real Response. A promise that
// resolves to undefined - or rejects - makes the browser render
// net::ERR_FAILED instead of a page. Every branch below ends in a guaranteed
// Response. The service worker is an enhancement, never a dependency: the site
// stays fully usable if it never installs.

// CACHE_VERSION is substituted with the running build's version and commit by
// handleServiceWorker (src/server/pwa.go) before this file is served, per
// AI.md PART 16: the cache name MUST embed the build stamp so every new
// deploy gets its own cache and `activate` below evicts the previous one -
// otherwise a browser that installed the worker before a fix shipped keeps
// serving the stale cached app.js/CSS forever, no matter how many times the
// server is redeployed.
const CACHE_VERSION = '__CACHE_VERSION__';
const CACHE_NAME = 'scourli-cache-' + CACHE_VERSION;
const STRINGS_CACHE = 'scourli-offline-strings';
const OFFLINE_VARIANT_KEY = '/__offline/current-variant';
const OFFLINE_CLIENT_STATE_PREFIX = '/__offline/client-state/';
const MAX_CACHE_BYTES = 50 * 1024 * 1024;
const STATIC_CACHE_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000;
const LARGE_CACHE_CHECK_BYTES = 1024 * 1024;
const API_PATH_ALIASES = new Set(['/graphql', '/api/graphql', '/mcp', '/api/mcp']);
const DEFAULT_STRINGS = {
  lang: 'en', dir: 'ltr', theme: 'dark', title: 'Offline', heading: 'You are offline',
  message: 'This page could not be loaded and no cached copy is available. Check your connection and try again.',
  unavailable_title: 'Site unavailable',
  unavailable_heading: 'This page could not be loaded',
  unavailable_message: 'The site did not respond. Select Reload page to try again.',
  reload: 'Reload page'
};
const STATIC_ASSETS = [
  '/static/images/logo.svg?v=__CACHE_VERSION__',
  '/static/css/common.css?v=__CACHE_VERSION__',
  '/static/css/components.css?v=__CACHE_VERSION__',
  '/static/css/public.css?v=__CACHE_VERSION__',
  '/static/js/app.js?v=__CACHE_VERSION__',
  '/static/js/docs-swagger.js?v=__CACHE_VERSION__',
  '/static/js/docs-graphql.js?v=__CACHE_VERSION__',
  '/static/images/favicon.svg?v=__CACHE_VERSION__',
  '/static/images/favicon.ico?v=__CACHE_VERSION__',
  '/static/images/favicon-16.png?v=__CACHE_VERSION__',
  '/static/images/favicon-32.png?v=__CACHE_VERSION__',
  '/static/images/favicon-48.png?v=__CACHE_VERSION__',
  '/static/icons/ios-share.svg?v=__CACHE_VERSION__',
  '/static/icons/icon-72.png?v=__CACHE_VERSION__',
  '/static/icons/icon-96.png?v=__CACHE_VERSION__',
  '/static/icons/icon-128.png?v=__CACHE_VERSION__',
  '/static/icons/icon-144.png?v=__CACHE_VERSION__',
  '/static/icons/icon-152.png?v=__CACHE_VERSION__',
  '/static/icons/icon-180.png?v=__CACHE_VERSION__',
  '/static/icons/icon-192.png?v=__CACHE_VERSION__',
  '/static/icons/icon-384.png?v=__CACHE_VERSION__',
  '/static/icons/icon-192.svg?v=__CACHE_VERSION__',
  '/static/icons/icon-512.png?v=__CACHE_VERSION__',
  '/static/icons/icon-512.svg?v=__CACHE_VERSION__',
  '/static/icons/icon-maskable-192.png?v=__CACHE_VERSION__',
  '/static/icons/icon-maskable-512.png?v=__CACHE_VERSION__',
  '/static/icons/shortcut-preferences.png?v=__CACHE_VERSION__',
  '/static/splash/iphone-1179x2556.png?v=__CACHE_VERSION__',
  '/static/splash/iphone-1284x2778.png?v=__CACHE_VERSION__',
  '/static/screenshots/desktop.png?v=__CACHE_VERSION__',
  '/static/screenshots/mobile.png?v=__CACHE_VERSION__',
  '/manifest.json'
];

// Pre-cache static assets only when they return successful non-redirect responses.
function precacheStaticAssets() {
  return caches.open(CACHE_NAME).then((cache) => Promise.all(STATIC_ASSETS.map((asset) =>
    fetchWithTimeout(new Request(asset, { redirect: 'manual' }), 30000)
      .then((response) => {
        if (response.ok && !response.redirected && response.type !== 'opaqueredirect') {
          return putBoundedCacheResponse(cache, asset, response, true);
        }
      })
      .catch(() => {})
  )));
}

async function cachedResponseSize(response) {
  const storedSize = Number(response.headers.get('X-Offline-Cache-Bytes'));
  if (Number.isFinite(storedSize) && storedSize >= 0) return storedSize;
  return (await response.clone().arrayBuffer()).byteLength;
}

let cacheWriteQueue = Promise.resolve();
function putBoundedCacheResponse(cache, request, response, staticAsset = false) {
  const write = cacheWriteQueue.then(() => writeBoundedCacheResponse(cache, request, response, staticAsset));
  cacheWriteQueue = write.then(() => undefined, () => undefined);
  return write;
}

async function writeBoundedCacheResponse(cache, request, response, staticAsset = false) {
  const body = await response.clone().arrayBuffer();
  const size = body.byteLength;
  if (size > MAX_CACHE_BYTES) return false;

  const now = Date.now();
  const keys = await cache.keys();
  const entries = [];
  let totalBytes = 0;
  for (const key of keys) {
    const cached = await cache.match(key);
    if (!cached) continue;
    const cachedAt = Number(cached.headers.get('X-Offline-Cached-At'));
    const expiresAt = Number(cached.headers.get('X-Offline-Expires-At'));
    if (expiresAt && now >= expiresAt) {
      await cache.delete(key);
      continue;
    }
    const entrySize = await cachedResponseSize(cached);
    entries.push({ key, cachedAt: cachedAt || 0, size: entrySize });
    totalBytes += entrySize;
  }

  while (totalBytes + size > MAX_CACHE_BYTES && entries.length > 0) {
    entries.sort((left, right) => left.cachedAt - right.cachedAt);
    const oldest = entries.shift();
    if (await cache.delete(oldest.key)) totalBytes -= oldest.size;
  }
  if (totalBytes + size > MAX_CACHE_BYTES) return false;

  if (size >= LARGE_CACHE_CHECK_BYTES && self.navigator && self.navigator.storage
      && typeof self.navigator.storage.estimate === 'function') {
    try {
      const estimate = await self.navigator.storage.estimate();
      if (!Number.isFinite(estimate.usage) || !Number.isFinite(estimate.quota)
          || estimate.usage + size > estimate.quota) return false;
    } catch (error) {
      return false;
    }
  }

  const headers = new Headers(response.headers);
  // Fetch exposes decoded bytes, so discard the upstream wire-size headers.
  headers.delete('Content-Encoding');
  headers.delete('Content-Length');
  headers.set('X-Offline-Cached-At', String(now));
  headers.set('X-Offline-Cache-Bytes', String(size));
  if (staticAsset) headers.set('X-Offline-Expires-At', String(now + STATIC_CACHE_MAX_AGE_MS));
  await cache.put(request, new Response(body, {
    status: response.status,
    statusText: response.statusText,
    headers: headers
  }));
  return true;
}

async function matchFreshStaticAsset(cache, request) {
  const cached = await cache.match(request);
  if (!cached) return null;
  const expiresAt = Number(cached.headers.get('X-Offline-Expires-At'));
  if (!expiresAt || Date.now() >= expiresAt) {
    await cache.delete(request);
    return null;
  }
  return cached;
}

// INSTALL - pre-cache static assets. An updated worker waits for user approval.
self.addEventListener('install', (event) => {
  event.waitUntil(
    precacheStaticAssets()
  );
});

// ACTIVATE - clean old caches, then take control immediately
self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(
        keys
          .filter((key) => key.startsWith('scourli-cache-') && key !== CACHE_NAME)
          .map((key) => caches.delete(key))
      ))
      .then(() => self.clients.claim())
  );
});

// Store the last rendered variant in Cache API state so it survives worker restarts.
self.addEventListener('message', (event) => {
  const data = event.data || {};
  if (data.type === 'SKIP_WAITING') {
    self.skipWaiting();
    return;
  }
  if (data.type === 'OFFLINE_VARIANT' && validOfflineVariant(data.variant || '')) {
    event.waitUntil(caches.open(CACHE_NAME).then((cache) =>
      cache.put(OFFLINE_VARIANT_KEY, new Response(data.variant))
    ));
    return;
  }
  if (data.type === 'OFFLINE_STATE' && typeof data.online === 'boolean' && event.source?.id) {
    const key = OFFLINE_CLIENT_STATE_PREFIX + encodeURIComponent(event.source.id);
    event.waitUntil(caches.open(STRINGS_CACHE).then((cache) =>
      cache.put(key, new Response(data.online ? 'online' : 'offline'))
    ));
  }
});

// A navigation never waits on the network forever. Search requests can take
// longer than ordinary pages because the server aggregates remote engines.
const NAV_TIMEOUT_MS = 8000;
const FETCH_TIMEOUT_MS = 30000;
function fetchWithTimeout(request, timeoutMs = FETCH_TIMEOUT_MS) {
  const controller = new AbortController();
  const signal = request.signal;
  const abortFromRequest = () => controller.abort();
  let timedOut = false;
  if (signal) {
    if (signal.aborted) controller.abort();
    else signal.addEventListener('abort', abortFromRequest, { once: true });
  }
  const timeout = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, timeoutMs);
  return fetch(request, { signal: controller.signal }).catch((error) => {
    if (timedOut) {
      const timeoutError = new Error('Request timed out');
      timeoutError.name = 'TimeoutError';
      throw timeoutError;
    }
    throw error;
  }).finally(() => {
    clearTimeout(timeout);
    if (signal) signal.removeEventListener('abort', abortFromRequest);
  });
}

async function fetchNavigation(request) {
  const deadline = Date.now() + NAV_TIMEOUT_MS;
  try {
    return await fetchWithTimeout(request, NAV_TIMEOUT_MS);
  } catch (error) {
    const remaining = deadline - Date.now();
    if (error.name === 'TimeoutError' || request.signal?.aborted || remaining <= 0) {
      throw error;
    }
    return fetchWithTimeout(request, remaining);
  }
}

// The strings cache contains the visitor's last server-translated offline text.
// English is used only before a page has stored that translation.
function escapeHtml(text) {
  return String(text).replace(/[&<>\"]/g, (character) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;'
  }[character]));
}

async function offlineFallbackResponse(request, clientId) {
  let strings = DEFAULT_STRINGS;
  try {
    const stored = await (await caches.open(STRINGS_CACHE)).match('/offline-strings.json');
    if (stored) strings = Object.assign({}, DEFAULT_STRINGS, await stored.json());
  } catch (error) {
    strings = DEFAULT_STRINGS;
  }
  let offline = self.navigator.onLine === false;
  if (clientId) {
    try {
      const state = await (await caches.open(STRINGS_CACHE)).match(OFFLINE_CLIENT_STATE_PREFIX + encodeURIComponent(clientId));
      if (state) offline = (await state.text()) === 'offline';
    } catch (error) {
      // The worker's network state remains the fallback when Cache API is unavailable.
    }
  }
  const title = offline ? strings.title : strings.unavailable_title;
  const heading = offline ? strings.heading : strings.unavailable_heading;
  const message = offline ? strings.message : strings.unavailable_message;
  const theme = ['dark', 'light', 'auto'].includes(strings.theme) ? strings.theme : 'dark';
  return new Response(
    '<!doctype html><html lang="' + escapeHtml(strings.lang) + '" dir="' + escapeHtml(strings.dir) + '" class="theme-' + theme + '"><head><meta charset="utf-8">'
      + '<meta name="viewport" content="width=device-width,initial-scale=1">'
      + '<meta name="color-scheme" content="dark light">'
      + '<link rel="stylesheet" href="/static/css/common.css?v=' + encodeURIComponent(CACHE_VERSION) + '">'
      + '<link rel="stylesheet" href="/static/css/components.css?v=' + encodeURIComponent(CACHE_VERSION) + '">'
      + '<link rel="stylesheet" href="/static/css/public.css?v=' + encodeURIComponent(CACHE_VERSION) + '">'
      + '<title>' + escapeHtml(title) + '</title></head><body>'
      + '<main id="main-content" class="site-main container stack"><section class="section-card stack" role="alert">'
      + '<h1 class="page-title">' + escapeHtml(heading) + '</h1><p>' + escapeHtml(message) + '</p>'
      + '<p><a class="btn btn-primary" href="' + escapeHtml(new URL(request.url).pathname + new URL(request.url).search) + '">' + escapeHtml(strings.reload) + '</a></p>'
      + '</section></main></body></html>',
    { status: 503, statusText: 'Service Unavailable',
      headers: { 'Content-Type': 'text/html; charset=utf-8' } }
  );
}

// Bang searches are server-recognized redirects. Leave them to the browser so
// the HTTP redirect is followed as a top-level navigation, never converted to
// the offline fallback or stored in the page cache.
function isPotentialBangNavigation(url) {
  if (url.pathname !== '/search') return false;
  const query = (url.searchParams.get('q') || '').trim();
  return /(^|\s)![^\s]+/.test(query);
}

function validOfflineVariant(variant) {
  return /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(variant);
}

function offlineKey(variant, url) {
  return new Request(url.origin + '/__offline/' + variant + url.pathname + url.search);
}

async function currentOfflineVariant(cache) {
  const stored = await cache.match(OFFLINE_VARIANT_KEY);
  return stored ? stored.text() : '';
}

async function deleteOfflineCopies(cache, url) {
  const wanted = url.pathname + url.search;
  for (const key of await cache.keys()) {
    const path = new URL(key.url).pathname + new URL(key.url).search;
    if (!path.startsWith('/__offline/')) continue;
    const remainder = path.slice('/__offline/'.length);
    const separator = remainder.indexOf('/');
    if (separator > 0 && remainder.slice(separator) === wanted) await cache.delete(key);
  }
}

function offlineRequestKey(variant, request) {
  const url = new URL(request.url);
  return offlineKey(variant, url);
}

// FETCH - every response path resolves to a real Response
self.addEventListener('fetch', (event) => {
  const request = event.request;
  const url = new URL(request.url);

  // Only same-origin GET is handled here; everything else falls through to the
  // browser untouched (never call respondWith for it)
  if (request.method !== 'GET' || url.origin !== self.location.origin) {
    return;
  }

  // API calls are network-only - never intercept
  if (url.pathname.startsWith('/api/') || API_PATH_ALIASES.has(url.pathname)) {
    return;
  }

  // The browser must see the server's direct bang redirect and follow it.
  if (request.mode === 'navigate' && isPotentialBangNavigation(url)) {
    return;
  }

  // Navigations (page loads): redirected responses are treated as network
  // failures. Search bangs bypass interception above and follow their direct
  // redirects in the browser.
  if (request.mode === 'navigate') {
    event.respondWith(
      fetchNavigation(request)
        .then(async (response) => {
          if (response.redirected || response.type === 'opaqueredirect') {
            throw new Error('redirected navigation response');
          }
          try {
            const cache = await caches.open(CACHE_NAME);
            const variant = response.headers.get('X-Offline-Variant') || '';
            if (response.ok && response.headers.get('X-Offline-Cache') === 'public' && validOfflineVariant(variant)) {
              await putBoundedCacheResponse(cache, offlineRequestKey(variant, request), response);
            } else {
              await deleteOfflineCopies(cache, url);
            }
          } catch (error) {
            // Cache failures must not replace a valid network response.
          }
          return response;
        })
        .catch(async () => {
          try {
            const cache = await caches.open(CACHE_NAME);
            const variant = await currentOfflineVariant(cache);
            const cached = validOfflineVariant(variant)
              ? await cache.match(offlineRequestKey(variant, request))
              : null;
            if (cached) return cached;
          } catch (error) {
            // Fall through to the synthesized response if cache lookup fails.
          }
          return offlineFallbackResponse(request, event.clientId);
        })
    );
    return;
  }

  // Generated stylesheets vary with configuration or theme and must be
  // refreshed from the server before the version-stamped cache is used.
  if (['/static/css/runtime.css', '/static/css/swagger-theme.css', '/static/css/graphql-theme.css'].includes(url.pathname)) {
    event.respondWith(
      fetchWithTimeout(request)
        .then((response) => {
          if (response.ok && !response.redirected) {
            const clone = response.clone();
            caches.open(CACHE_NAME).then((cache) => putBoundedCacheResponse(cache, request, clone, true)).catch(() => {});
          }
          return response;
        })
        .catch(async () =>
          (await caches.match(request))
            || new Response('', { status: 504, statusText: 'Gateway Timeout' })
        )
    );
    return;
  }

  // Static assets: cache-first, then network, then a GUARANTEED 504
  if (url.pathname.startsWith('/static/') || url.pathname === '/manifest.json') {
    event.respondWith(
      caches.open(CACHE_NAME)
        .then((cache) => matchFreshStaticAsset(cache, request))
        .then((cached) => cached || fetchWithTimeout(request).then((response) => {
          if (response.ok && !response.redirected) {
            const clone = response.clone();
            caches.open(CACHE_NAME).then((cache) => putBoundedCacheResponse(cache, request, clone, true)).catch(() => {});
          }
          return response;
        }))
        .catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' }))
    );
    return;
  }

  // Everything else: network-first, then cache, then a GUARANTEED 504
  event.respondWith(
    fetchWithTimeout(request)
      .catch(async () =>
        (await caches.match(request))
          || new Response('', { status: 504, statusText: 'Gateway Timeout' })
      )
  );
});
