/* BorderSquirrel Service Worker — static shell cache, Web Push & Badging. */
'use strict';

const CACHE_NAME = 'bsq-shell-v8';
const API_SEGMENT = 'api/';
const INDEX_PATH = './index.html';
const DEFAULT_DEEP_LINK = './';
const BADGE_FALLBACK_COUNT = 1;
const DECLARATIVE_WEB_PUSH_VERSION = 8030;

const STATIC_SHELL_URLS = [
  './',
  './index.html',
  './styles.css',
  './app.js',
  './mermaid.js',
  './manifest.webmanifest',
  './icons/icon-32.png',
  './icons/icon-180.png',
  './icons/icon-192.png',
  './icons/icon-512.png',
  './apple-touch-icon.png',
  './favicon.png',
];

const STATIC_SHELL_PATHNAMES = new Set(
  STATIC_SHELL_URLS.map((u) => new URL(u, self.location.href).pathname)
);

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(CACHE_NAME)
      .then((cache) => cache.addAll(STATIC_SHELL_URLS))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(
        keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k))
      ))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') {
    return;
  }

  const url = new URL(req.url);
  if (url.origin !== self.location.origin) {
    return;
  }
  const scopePath = new URL('./', self.location.href).pathname;
  const relPath = url.pathname.startsWith(scopePath)
    ? url.pathname.slice(scopePath.length)
    : url.pathname.replace(/^\//, '');
  // Never cache or intercept API / SSE routes.
  if (relPath === 'api' || relPath.startsWith(API_SEGMENT)) {
    return;
  }

  if (req.mode === 'navigate') {
    event.respondWith(
      fetch(req).catch(() => caches.match(INDEX_PATH))
    );
    return;
  }

  event.respondWith(
    caches.match(req).then((cached) => {
      if (cached) {
        return cached;
      }
      return fetch(req).then((resp) => {
        if (resp && resp.ok && STATIC_SHELL_PATHNAMES.has(url.pathname)) {
          const copy = resp.clone();
          caches.open(CACHE_NAME).then((cache) => cache.put(req, copy));
        }
        return resp;
      });
    })
  );
});

self.addEventListener('push', (event) => {
  let payload = {};
  if (event.data) {
    try {
      payload = event.data.json();
    } catch (_err) {
      payload = { notification: { title: 'BorderSquirrel', body: event.data.text() } };
    }
  }

  const isDeclarative = payload && payload.web_push === DECLARATIVE_WEB_PUSH_VERSION;
  const notif = (isDeclarative && payload.notification) ? payload.notification : (payload.notification || payload);
  const title = notif.title || 'BorderSquirrel: Approval Needed';
  const body = notif.body || '';
  const data = Object.assign({}, notif.data || {});
  const bsqMeta = payload.bsq || payload.flightdeck || {};
  const deepLink = bsqMeta.deep_link
    || notif.navigate
    || data.deep_link
    || (data.approval_id ? './?tab=inbox&approval=' + encodeURIComponent(data.approval_id) : DEFAULT_DEEP_LINK);

  data.deep_link = deepLink;

  const options = {
    body,
    icon: './icons/icon-192.png',
    badge: './icons/icon-180.png',
    tag: data.approval_id || notif.tag || 'bsq-approval',
    renotify: false,
    data,
  };

  const tasks = [self.registration.showNotification(title, options)];
  if (self.navigator && typeof self.navigator.setAppBadge === 'function') {
    const count = typeof data.pending_count === 'number' ? data.pending_count : BADGE_FALLBACK_COUNT;
    tasks.push(self.navigator.setAppBadge(count).catch(() => {}));
  }

  event.waitUntil(Promise.all(tasks));
});

// Notification taps are navigation-only: they open/focus the PWA at a deep
// link. They never issue approval requests; approving needs an explicit tap
// on the in-app Approve button.
self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const data = (event.notification && event.notification.data) || {};
  const targetUrl = data.deep_link
    || (data.approval_id ? './?tab=inbox&approval=' + encodeURIComponent(data.approval_id) : DEFAULT_DEEP_LINK);

  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((windowClients) => {
      for (const client of windowClients) {
        if ('focus' in client) {
          return client.focus().then((focused) => {
            if (focused && 'navigate' in focused) {
              return focused.navigate(targetUrl).catch(() => {
                focused.postMessage({ type: 'flightdeck.navigate', url: targetUrl });
              });
            }
            return focused;
          });
        }
      }
      return self.clients.openWindow(targetUrl);
    })
  );
});

self.addEventListener('message', (event) => {
  const msg = event.data || {};
  if (msg.type === 'flightdeck.badge' && self.navigator) {
    const count = Number(msg.count) || 0;
    if (count > 0 && typeof self.navigator.setAppBadge === 'function') {
      self.navigator.setAppBadge(count).catch(() => {});
    } else if (count <= 0 && typeof self.navigator.clearAppBadge === 'function') {
      self.navigator.clearAppBadge().catch(() => {});
    }
  }
});
