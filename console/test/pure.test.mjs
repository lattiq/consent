import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import {
  esc,
  fmtAge,
  fmtCount,
  fmtTime,
  problemText,
  shortHash,
  stateTone,
  sumCounts,
  systemTone,
} from '../format.js';
import {
  currentCursor,
  goNext,
  goPrev,
  hasNext,
  hasPrev,
  newPager,
  pageNumber,
  withNext,
} from '../pagination.js';
import { ApiError, createClient, queryString, tokenStore } from '../api.js';
import { overviewHtml, systemsHtml, verifyHtml } from '../views.js';
import { start } from '../demo/server.mjs';

test('esc escapes markup and quotes', () => {
  assert.equal(
    esc(`<img src="x" onerror='a'>&`),
    '&lt;img src=&quot;x&quot; onerror=&#39;a&#39;&gt;&amp;'
  );
  assert.equal(esc(null), '');
});

test('fmtTime keeps the server offset', () => {
  assert.equal(fmtTime('2026-10-08T10:15:00+05:30'), '2026-10-08 10:15 +05:30');
  assert.equal(fmtTime('2026-10-08T10:15:00.123Z'), '2026-10-08 10:15 UTC');
  assert.equal(fmtTime(undefined), '-');
  assert.equal(fmtTime('garbage'), 'garbage');
});

test('fmtAge shows the two largest units', () => {
  const now = new Date('2026-10-08T12:00:00Z');
  assert.equal(fmtAge('2026-10-05T07:30:00Z', now), '3d 4h');
  assert.equal(fmtAge('2026-10-08T09:48:00Z', now), '2h 12m');
  assert.equal(fmtAge('2026-10-08T11:59:15Z', now), '45s');
  assert.equal(fmtAge('2026-10-08T12:00:00Z', now), '0s');
  assert.equal(fmtAge('nope', now), '-');
});

test('fmtCount groups in the Indian style', () => {
  assert.equal(fmtCount(812340), '8,12,340');
  assert.equal(fmtCount(undefined), '-');
});

test('shortHash abbreviates sha256 only', () => {
  assert.equal(shortHash(`sha256:${'ab'.repeat(32)}`), 'sha256:abababab…abab');
  assert.equal(shortHash(null), '-');
});

test('state and system tones', () => {
  assert.deepEqual(
    [
      'active',
      'superseded',
      'expired',
      'declined',
      'withdrawn',
      'never_asked',
    ].map(stateTone),
    ['ok', 'warn', 'warn', 'bad', 'bad', 'muted']
  );
  const sys = (cursor, total, overdue) => ({
    cursor,
    unacknowledged: { total, overdue, oldest_at: null },
  });
  assert.equal(systemTone(sys(5, 3, 1)), 'bad');
  assert.equal(systemTone(sys(5, 3, 0)), 'warn');
  assert.equal(systemTone(sys(null, 0, 0)), 'warn');
  assert.equal(systemTone(sys(5, 0, 0)), 'ok');
});

test('sumCounts and problemText', () => {
  assert.equal(sumCounts({ a: 2, b: 3 }), 5);
  assert.equal(sumCounts(undefined), 0);
  assert.equal(
    problemText(403, {
      type: 'urn:lattiq:consent:problem:forbidden',
      title: 'Forbidden',
      detail: 'role',
    }),
    'Forbidden (forbidden): role'
  );
  assert.equal(problemText(502, null), 'HTTP 502');
});

test('pager walks forward and back over opaque cursors', () => {
  let p = withNext(newPager(), 'c2');
  assert.equal(currentCursor(p), null);
  assert.ok(hasNext(p) && !hasPrev(p));
  p = withNext(goNext(p), 'c3');
  assert.equal(currentCursor(p), 'c2');
  assert.equal(pageNumber(p), 2);
  p = goPrev(p);
  assert.equal(currentCursor(p), null);
  assert.equal(p.next, 'c2');
  assert.equal(goPrev(p), p);
  assert.equal(goNext(withNext(newPager(), null)).index, 0);
});

test('a new forward step after going back drops the stale path', () => {
  let p = withNext(newPager(), 'a');
  p = withNext(goNext(p), 'b');
  p = goPrev(p);
  p = goNext(p);
  assert.deepEqual(p.cursors, [null, 'a']);
});

test('tokenStore keeps the token in the given storage and survives a broken one', () => {
  const mem = new Map();
  const store = tokenStore({
    getItem: k => mem.get(k) ?? null,
    setItem: (k, v) => mem.set(k, v),
    removeItem: k => mem.delete(k),
  });
  store.set('tok');
  assert.equal(store.get(), 'tok');
  store.clear();
  assert.equal(store.get(), '');
  const broken = tokenStore({
    getItem() {
      throw new Error('blocked');
    },
    setItem() {
      throw new Error('blocked');
    },
    removeItem() {
      throw new Error('blocked');
    },
  });
  broken.set('x');
  assert.equal(broken.get(), '');
});

test('queryString drops empty values and encodes the rest', () => {
  assert.equal(
    queryString({ purpose: 'a b', state: '', cursor: null, limit: 5 }),
    '?purpose=a+b&limit=5'
  );
  assert.equal(queryString(), '');
});

test('client sends the bearer only when a token is set and raises problems', async () => {
  const seen = [];
  const fetchFn = async (url, init) => {
    seen.push({ url, headers: init.headers });
    return url.endsWith('/stats') || url.includes('/principals/')
      ? new Response('{"x":1}', { status: 200 })
      : new Response(
          '{"type":"urn:lattiq:consent:problem:forbidden","title":"Forbidden","status":403}',
          { status: 403 }
        );
  };
  let token = '';
  const c = createClient({ base: '/v1', token: () => token, fetchFn });
  await c.stats();
  token = 'abc';
  await c.stats();
  assert.equal(seen[0].headers.Authorization, undefined);
  assert.equal(seen[1].headers.Authorization, 'Bearer abc');
  await assert.rejects(
    c.systems(),
    e =>
      e instanceof ApiError && e.status === 403 && /Forbidden/.test(e.message)
  );
  await c.artefact('a/b');
  assert.equal(seen.at(-1).url, '/v1/principals/a%2Fb');
});

test('views escape API strings and flag overdue systems', () => {
  const sys = {
    head: 10,
    items: [
      {
        system: '<b>x</b>',
        purposes: [],
        cursor: 3,
        last_read_at: null,
        lag: 7,
        unacknowledged: {
          total: 2,
          overdue: 1,
          oldest_at: '2026-10-08T08:00:00Z',
        },
      },
    ],
  };
  const html = systemsHtml(sys, new Date('2026-10-08T10:00:00Z'));
  assert.ok(!html.includes('<b>x'));
  assert.match(html, /row-bad/);
  assert.match(html, /Overdue/);
  assert.match(html, /2h 0m/);
  const stats = {
    as_of: '2026-10-08T10:00:00+05:30',
    config_version: 7,
    purposes: {
      p: {
        by_state: { active: 1000 },
        stale_notice: 0,
        notice_pending: 2,
        expiring_within_reminder: 0,
        needs_reconsent: 0,
      },
    },
    channels_30d: {},
    unacknowledged: {},
  };
  assert.match(overviewHtml(stats), /1,000/);
  assert.match(
    verifyHtml({
      ok: false,
      checks: ['signature'],
      failures: [{ check: 'signature', message: 'bad' }],
    }),
    /Verification failed/
  );
});

let server, base;
before(async () => {
  server = await start(0);
  base = `http://127.0.0.1:${server.address().port}`;
});
after(() => server.close());

test('demo serves the app and a paged /v1 that the client can read', async () => {
  const index = await fetch(`${base}/`);
  assert.match(await index.text(), /Consent console/);
  assert.equal((await fetch(`${base}/demo/server.mjs`)).status, 404);
  const c = createClient({ base: `${base}/v1` });
  const first = await c.principals({ purpose: 'loan-offers-sms' });
  assert.equal(first.data.items.length, 3);
  const second = await c.principals({
    purpose: 'loan-offers-sms',
    cursor: first.data.next_cursor,
  });
  assert.notEqual(
    second.data.items[0].principal,
    first.data.items[0].principal
  );
  const ev = await c.evidence('CUST-0042871', true);
  const verdict = await c.verify(ev.text);
  assert.equal(verdict.data.ok, true);
  await assert.rejects(c.artefact('unknown'), e => e.status === 404);
});
