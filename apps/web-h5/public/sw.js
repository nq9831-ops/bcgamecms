const CACHE_PREFIX = 'bcgame-static-'
const PRECACHE_MANIFEST_URL = '/precache-manifest.json'
const ROOT_STATIC_FILES = new Set(['/favicon.svg', '/manifest.webmanifest'])
const STATIC_DIRECTORIES = ['/assets/', '/icons/', '/images/']
let cacheName = `${CACHE_PREFIX}pending`

function isStaticAsset(url) {
  return ROOT_STATIC_FILES.has(url.pathname)
    || STATIC_DIRECTORIES.some((directory) => url.pathname.startsWith(directory))
}

async function cacheStatic(request, cache) {
  const response = await fetch(request)
  if (response.ok) await cache.put(request, response.clone())
  return response
}

self.addEventListener('install', (event) => {
  event.waitUntil(
    fetch(PRECACHE_MANIFEST_URL, { cache: 'no-store' })
      .then((response) => {
        if (!response.ok) throw new Error('Precache manifest unavailable')
        return response.json()
      })
      .then((manifest) => {
        cacheName = manifest.cacheName
        return caches.open(cacheName).then((cache) => cache.addAll(manifest.precache))
      })
      .then(() => self.skipWaiting()),
  )
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(
        keys.filter((key) => key.startsWith(CACHE_PREFIX) && key !== cacheName)
          .map((key) => caches.delete(key)),
      ))
      .then(() => self.clients.claim()),
  )
})

self.addEventListener('fetch', (event) => {
  const { request } = event
  if (request.method !== 'GET') return

  const url = new URL(request.url)
  if (url.origin !== self.location.origin) return
  if (url.pathname === '/v1' || url.pathname.startsWith('/v1/')) return

  if (isStaticAsset(url)) {
    const cachePromise = caches.open(cacheName)
    if (url.pathname.startsWith('/assets/')) {
      event.respondWith(
        cachePromise.then(async (cache) => {
          const cached = await cache.match(request)
          return cached ?? cacheStatic(request, cache)
        }),
      )
      return
    }

    // Public resources have stable URLs: serve the cached copy and refresh it in the background.
    const networkPromise = cachePromise
      .then((cache) => cacheStatic(request, cache))
      .catch(() => Response.error())
    event.waitUntil(networkPromise)
    event.respondWith(
      cachePromise.then(async (cache) => (await cache.match(request)) ?? networkPromise),
    )
    return
  }

  if (request.mode === 'navigate') {
    event.respondWith(
      fetch(request)
        .then(async (response) => {
          const contentType = response.headers.get('content-type') ?? ''
          if (response.ok && contentType.toLowerCase().includes('text/html')) {
            const cache = await caches.open(cacheName)
            await cache.put('/', response.clone()).catch(() => undefined)
          }
          return response
        })
        .catch(async () => {
          const cache = await caches.open(cacheName)
          return (await cache.match('/')) || Response.error()
        }),
    )
  }
})
