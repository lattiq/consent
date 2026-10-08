import assert from 'node:assert/strict';
import { test } from 'node:test';

import {
  ApiError,
  createClient,
  REQUEST_TIMEOUT_MS,
  tokenExpiry,
  tokenStore,
} from '../api.js';
import { loadConfig } from '../config.js';
import { CSP, start } from '../demo/server.mjs';

const jwt = claims =>
  `e30.${Buffer.from(JSON.stringify(claims)).toString('base64url')}.sig`;
const memory = () => {
  const map = new Map();
  return {
    getItem: k => map.get(k) ?? null,
    setItem: (k, v) => map.set(k, v),
    removeItem: k => map.delete(k),
  };
};

test('every request carries a 30 second timeout signal', async () => {
  let seen;
  const fetchFn = async (_url, init) => {
    seen = init.signal;
    return new Response('{}');
  };
  assert.equal(REQUEST_TIMEOUT_MS, 30000);
  await createClient({ fetchFn }).stats();
  assert.ok(seen instanceof AbortSignal);
  assert.equal(seen.aborted, false);
});

test('a timeout becomes a readable error', async () => {
  const fetchFn = async () => {
    throw Object.assign(new Error('x'), { name: 'TimeoutError' });
  };
  await assert.rejects(
    createClient({ fetchFn }).stats(),
    e => e instanceof ApiError && e.status === 0 && /in time/.test(e.message)
  );
});

test('aborting the navigation signal cancels the request in flight', async () => {
  const nav = new AbortController();
  const fetchFn = (_url, init) =>
    new Promise((_ok, fail) =>
      init.signal.addEventListener('abort', () =>
        fail(Object.assign(new Error('aborted'), { name: 'AbortError' }))
      )
    );
  const pending = createClient({ fetchFn, signal: () => nav.signal }).stats();
  nav.abort();
  await assert.rejects(
    pending,
    e => e instanceof ApiError && /cancelled/.test(e.message)
  );
});

test('tokenExpiry reads exp from a JWT and returns null otherwise', () => {
  assert.equal(tokenExpiry(jwt({ exp: 1900000000 })), 1900000000);
  assert.equal(tokenExpiry(jwt({ sub: 'a' })), null);
  assert.equal(tokenExpiry('opaque-token'), null);
  assert.equal(tokenExpiry('a.!!!.c'), null);
});

test('an expired token is removed on read and reported', () => {
  const storage = memory();
  let now = Date.parse('2026-10-08T10:00:00Z');
  const store = tokenStore(storage, () => now);
  const exp = Math.floor(now / 1000) + 60;
  store.set(jwt({ exp }));
  assert.ok(store.get());
  assert.equal(store.expired(), false);
  now += 61000;
  assert.equal(store.get(), '');
  assert.equal(store.expired(), true);
  assert.equal(storage.getItem('clm.console.token'), null);
  store.set('opaque');
  assert.equal(store.get(), 'opaque');
  assert.equal(store.expired(), false);
});

test('config.json sets the API base; anything unusable falls back', async () => {
  const reply =
    (body, status = 200) =>
    async () =>
      new Response(typeof body === 'string' ? body : JSON.stringify(body), {
        status,
      });
  assert.deepEqual(await loadConfig(reply({ apiBase: '/api/v1/' })), {
    apiBase: '/api/v1',
  });
  assert.deepEqual(
    await loadConfig(reply({ apiBase: 'https://c.example/v1' })),
    { apiBase: 'https://c.example/v1' }
  );
  for (const bad of [
    reply({ apiBase: 'javascript:alert(1)' }),
    reply({ apiBase: '//evil.example' }),
    reply({ apiBase: 5 }),
    reply({}),
    reply('not json'),
    reply({}, 404),
    async () => {
      throw new Error('offline');
    },
  ])
    assert.deepEqual(await loadConfig(bad), {});
});

test('the demo server sends a Content-Security-Policy on the console files', async () => {
  const server = await start(0);
  try {
    const res = await fetch(
      `http://127.0.0.1:${server.address().port}/index.html`
    );
    assert.equal(res.headers.get('content-security-policy'), CSP);
    assert.match(CSP, /default-src 'self'/);
    const missing = await fetch(
      `http://127.0.0.1:${server.address().port}/config.json`
    );
    assert.equal(missing.status, 404);
  } finally {
    server.close();
  }
});
