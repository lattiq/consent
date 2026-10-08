import assert from 'node:assert/strict';
import { test } from 'node:test';

import { ConsentClient, ConsentError, type FeedEntry } from '../src/index.ts';

interface Call {
  method: string;
  url: URL;
  headers: Headers;
  body: unknown;
}

type Reply = {
  status?: number;
  type?: string;
  headers?: Record<string, string>;
  body: unknown;
};

function mock(...replies: Reply[]) {
  return mockWith({}, ...replies);
}

function mockWith(
  extra: { maxRetries?: number; sleep?: (ms: number) => Promise<void> },
  ...replies: Reply[]
) {
  const calls: Call[] = [];
  const f = async (
    input: string | URL | Request,
    init?: RequestInit
  ): Promise<Response> => {
    calls.push({
      method: init?.method ?? 'GET',
      url: new URL(input.toString()),
      headers: new Headers(init?.headers),
      body: init?.body ? JSON.parse(init.body as string) : undefined,
    });
    const r = replies.shift();
    assert.ok(r, 'unexpected request');
    return new Response(JSON.stringify(r.body), {
      status: r.status ?? 200,
      headers: {
        'Content-Type': r.type ?? 'application/json',
        ...r.headers,
      },
    });
  };
  const client = new ConsentClient({
    baseUrl: 'https://consent.example.com/',
    token: 'ck_k1_secret',
    fetch: f as typeof fetch,
    ...extra,
  });
  return { client, calls };
}

const stopEvent = {
  id: '019254f0-1a2b-7c3d-8e4f-0a1b2c3d4e5f',
  type: 'withdrawn',
  at: '2026-10-08T10:15:00+05:30',
  principal: 'CUST-0099120',
  n: 3,
  prev: 'sha256:0e1d2c3b4a5f6e7d8c9b0a1f2e3d4c5b6a7f8e9d0c1b2a3f4e5d6c7b8a9f0e1d',
  config_version: 7,
  system: 'mobile-app',
  purpose: 'loan-offers-sms',
  choice: 'decline',
};

test('check sends the body and returns results in order', async () => {
  const { client, calls } = mock({
    body: {
      results: [
        {
          principal: 'CUST-0042871',
          purpose: 'loan-offers-sms',
          valid: true,
          basis: 'consent',
          until: '2027-09-01T09:00:00+05:30',
        },
        {
          principal: 'CUST-0099120',
          purpose: 'loan-offers-sms',
          valid: false,
          reason: 'withdrawn',
        },
      ],
    },
  });
  const results = await client.check(
    ['CUST-0042871', 'CUST-0099120'],
    ['loan-offers-sms']
  );
  assert.equal(results[0]?.valid, true);
  assert.equal(results[1]?.reason, 'withdrawn');
  const call = calls[0]!;
  assert.equal(call.url.href, 'https://consent.example.com/v1/checks');
  assert.equal(call.headers.get('authorization'), 'Bearer ck_k1_secret');
  assert.match(call.headers.get('user-agent') ?? '', /^lattiq-consent-ts\//);
  assert.deepEqual(call.body, {
    principals: ['CUST-0042871', 'CUST-0099120'],
    purposes: ['loan-offers-sms'],
  });
  assert.equal(call.headers.get('idempotency-key'), null);
});

test('capture adds an Idempotency-Key unless the caller passes one', async () => {
  const ok = { body: { events: [], artefact: {} }, status: 201 };
  const { client, calls } = mock(ok, ok);
  const req = {
    principal: 'CUST-0042871',
    actor: { type: 'principal' as const },
    channel: 'app',
    method: 'screen' as const,
    choices: [{ purpose: 'loan-offers-sms', choice: 'decline' as const }],
  };
  await client.capture(req);
  await client.capture(req, { idempotencyKey: 'retry-1' });
  assert.match(
    calls[0]!.headers.get('idempotency-key') ?? '',
    /^[0-9a-f-]{36}$/
  );
  assert.equal(calls[1]!.headers.get('idempotency-key'), 'retry-1');
});

test('problem+json becomes a ConsentError with every field', async () => {
  const { client } = mock({
    status: 409,
    type: 'application/problem+json',
    body: {
      type: 'urn:lattiq:consent:problem:capture_refused',
      title: 'Capture refused',
      status: 409,
      errors: [
        {
          purpose: 'partner-cross-sell',
          code: 'reask_too_soon',
          reask_after: '2026-12-01T00:00:00+05:30',
        },
      ],
    },
  });
  await assert.rejects(
    client.capture({
      principal: 'p',
      actor: { type: 'principal' },
      channel: 'app',
      method: 'screen',
      choices: [],
    }),
    (e: unknown) => {
      assert.ok(e instanceof ConsentError);
      assert.equal(e.status, 409);
      assert.equal(e.code, 'capture_refused');
      assert.equal(e.errors[0]?.code, 'reask_too_soon');
      assert.equal(e.errors[0]?.purpose, 'partner-cross-sell');
      return true;
    }
  );
});

test('a non-problem failure still raises ConsentError', async () => {
  const f = async () =>
    new Response('bad gateway', { status: 502, statusText: 'Bad Gateway' });
  const client = new ConsentClient({
    baseUrl: 'https://x',
    fetch: f as typeof fetch,
  });
  await assert.rejects(
    client.jwks(),
    (e: unknown) =>
      e instanceof ConsentError && e.status === 502 && e.code === ''
  );
});

test('history follows next_cursor', async () => {
  const { client, calls } = mock(
    { body: { items: [{ ...stopEvent, n: 1 }], next_cursor: 'c2' } },
    { body: { items: [{ ...stopEvent, n: 2 }], next_cursor: null } }
  );
  const ns: number[] = [];
  for await (const ev of client.history('CUST-0099120', 1)) ns.push(ev.n);
  assert.deepEqual(ns, [1, 2]);
  assert.equal(calls[0]!.url.search, '?limit=1');
  assert.equal(calls[1]!.url.search, '?cursor=c2&limit=1');
});

test('notice passes language and version as query parameters', async () => {
  const { client, calls } = mock({
    body: {
      id: 'onboarding',
      version: 5,
      language: 'hi',
      hash: 'sha256:x',
      text: 't',
      current: true,
      languages: ['hi'],
    },
  });
  const n = await client.notice('onboarding', 'hi', 5);
  assert.equal(n.version, 5);
  assert.equal(calls[0]!.url.search, '?lang=hi&version=5');
});

test('feed iterates pages and exposes the cursor', async () => {
  const entry = (seq: number): FeedEntry => ({
    seq,
    ack_required: false,
    event: { ...stopEvent, id: `e${seq}` },
  });
  const { client, calls } = mock(
    { body: { items: [entry(1), entry(2)], next_cursor: 2, head: 5 } },
    { body: { items: [entry(5)], next_cursor: 5, head: 5 } }
  );
  const feed = client.feed(0, 2);
  const seen: number[] = [];
  for await (const e of feed) {
    seen.push(e.seq);
    assert.equal(feed.cursor, e.seq);
  }
  assert.deepEqual(seen, [1, 2, 5]);
  assert.equal(feed.cursor, 5);
  assert.equal(calls[1]!.url.searchParams.get('cursor'), '2');
});

test('a quiet feed still advances the cursor', async () => {
  const { client } = mock({
    body: { items: [], next_cursor: 100000, head: 100000 },
  });
  const feed = client.feed();
  for await (const _ of feed) assert.fail('no entries expected');
  assert.equal(feed.cursor, 100000);
});

test('follow acks stop events only after the handler succeeds', async () => {
  const stop: FeedEntry = { seq: 7, ack_required: true, event: stopEvent };
  const info: FeedEntry = {
    seq: 8,
    ack_required: false,
    event: { ...stopEvent, id: 'other', type: 'config_published' },
  };
  const { client, calls } = mock(
    { body: { items: [stop, info], next_cursor: 8, head: 8 } },
    { body: { acknowledged: 1, rejected: [] } }
  );
  const ctl = new AbortController();
  const handled: string[] = [];
  await client.follow(
    e => {
      handled.push(e.event.id);
      if (e.seq === 8) ctl.abort();
    },
    { signal: ctl.signal }
  );
  assert.deepEqual(handled, [stopEvent.id, 'other']);
  assert.equal(calls.length, 2);
  assert.equal(calls[1]!.url.pathname, '/v1/feed/acks');
  assert.deepEqual(calls[1]!.body, { events: [stopEvent.id] });
});

test('follow does not ack when the handler throws', async () => {
  const { client, calls } = mock({
    body: {
      items: [{ seq: 7, ack_required: true, event: stopEvent }],
      next_cursor: 7,
      head: 7,
    },
  });
  await assert.rejects(
    client.follow(() => {
      throw new Error('downstream down');
    }),
    /downstream down/
  );
  assert.equal(calls.length, 1);
});

const limited = (retryAfter?: string): Reply => ({
  status: 429,
  type: 'application/problem+json',
  headers: retryAfter ? { 'Retry-After': retryAfter } : {},
  body: {
    type: 'urn:lattiq:consent:problem:rate_limited',
    title: 'Rate limited',
    status: 429,
  },
});

test('a 429 is retried after Retry-After', async () => {
  const waits: number[] = [];
  const { client, calls } = mockWith(
    { sleep: async ms => void waits.push(ms) },
    limited('7'),
    limited('7'),
    { body: { results: [] } }
  );
  assert.deepEqual(await client.check(['A'], ['p']), []);
  assert.equal(calls.length, 3);
  assert.deepEqual(waits, [7000, 7000]);
});

test('a 429 is thrown when retries run out, with retryAfterMs', async () => {
  const waits: number[] = [];
  const { client, calls } = mockWith(
    { maxRetries: 1, sleep: async ms => void waits.push(ms) },
    limited(),
    limited()
  );
  await assert.rejects(client.check(['A'], ['p']), (e: unknown) => {
    assert.ok(e instanceof ConsentError);
    assert.equal(e.status, 429);
    assert.equal(e.code, 'rate_limited');
    return true;
  });
  assert.equal(calls.length, 2);
  assert.deepEqual(waits, [1000]);
});

test('a Retry-After over 30 seconds is not slept through', async () => {
  const { client, calls } = mockWith(
    {
      sleep: async () => {
        throw new Error('slept');
      },
    },
    limited('120')
  );
  await assert.rejects(client.check(['A'], ['p']), (e: unknown) => {
    assert.ok(e instanceof ConsentError);
    assert.equal(e.retryAfterMs, 120_000);
    return true;
  });
  assert.equal(calls.length, 1);
});

test('maxRetries 0 and other statuses are not retried', async () => {
  const off = mockWith({ maxRetries: 0 }, limited('1'));
  await assert.rejects(off.client.check(['A'], ['p']), ConsentError);
  assert.equal(off.calls.length, 1);

  const down = mockWith(
    {},
    {
      status: 503,
      type: 'application/problem+json',
      headers: { 'Retry-After': '1' },
      body: {
        type: 'urn:lattiq:consent:problem:storage_unavailable',
        status: 503,
      },
    }
  );
  await assert.rejects(down.client.check(['A'], ['p']), ConsentError);
  assert.equal(down.calls.length, 1);
});
