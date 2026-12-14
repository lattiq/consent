import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { PURPOSES, start } from '../demo/server.mjs';

let server, base;
before(async () => {
  server = await start({ port: 0 });
  base = `http://127.0.0.1:${server.address().port}`;
});
after(() => new Promise(ok => server.close(ok)));

const get = p => fetch(base + p);
async function post(body, key) {
  const res = await fetch(`${base}/proxy/captures`, {
    method: 'POST',
    headers: {
      'content-type': 'application/json',
      ...(key && { 'idempotency-key': key }),
    },
    body: JSON.stringify(body),
  });
  return { status: res.status, body: await res.json() };
}
const notice = async (lang = 'en') =>
  (await get(`/proxy/notices/onboarding?lang=${lang}`)).json();
const ref = n => ({
  id: n.id,
  version: n.version,
  language: n.language,
  hash: n.hash,
});

test('the notice defaults to English without lang', async () => {
  const res = await get('/proxy/notices/onboarding');
  assert.equal(res.status, 200);
  assert.equal((await res.json()).language, 'en');
});

test('screens and scripts are served', async () => {
  for (const [path, needle] of [
    ['/', '<consent-notice'],
    ['/demo/banner.html', '<consent-banner'],
    ['/manage.html', '<consent-manage'],
    ['/consent-notice.js', 'customElements.define'],
    ['/consent-banner.js', 'consent'],
    ['/consent-manage.js', 'customElements.define'],
  ]) {
    const res = await get(path);
    assert.equal(res.status, 200, path);
    assert.ok((await res.text()).includes(needle), path);
  }
  assert.equal((await get('/test/pure.test.mjs')).status, 404);
  assert.equal((await get('/..%2f..%2fREADME.md')).status, 404);
});

test('demo purposes match the lending example config', async () => {
  const cfg = await readFile(
    new URL('../../../backend/examples/lending/config.yaml', import.meta.url),
    'utf8'
  );
  for (const p of PURPOSES) assert.ok(cfg.includes(`- id: ${p.id}`), p.id);
});

test('notice: contract fields, hash is sha256 of the served text', async () => {
  for (const lang of ['en', 'hi']) {
    const n = await notice(lang);
    assert.equal(n.language, lang);
    assert.equal(
      n.hash,
      `sha256:${createHash('sha256').update(n.text).digest('hex')}`
    );
    assert.ok(n.text.endsWith('\n') && !n.text.endsWith('\n\n'));
    assert.deepEqual(n.display_placeholders, []);
    assert.ok(!n.text.includes('{{'));
    assert.equal(n.purposes.length, 4);
  }
  assert.equal((await get('/proxy/notices/onboarding?lang=ta')).status, 404);
});

test('capture round trip: accept, replay, withdraw', async () => {
  const n = await notice('hi');
  const body = {
    principal: 'SMOKE-1',
    actor: { type: 'principal' },
    channel: 'web',
    method: 'screen',
    notice: ref(n),
    choices: [
      { purpose: 'loan-underwriting', choice: 'accept', preselected: false },
      { purpose: 'partner-cross-sell', choice: 'accept', preselected: false },
    ],
  };
  const first = await post(body, 'k1');
  assert.equal(first.status, 201);
  assert.equal(
    first.body.artefact.purposes['partner-cross-sell'].state,
    'active'
  );
  assert.equal(first.body.events.length, 2);
  assert.deepEqual(
    (await post(body, 'k1')).body.events.map(e => e.event_id),
    first.body.events.map(e => e.event_id)
  );
  assert.equal(
    (await post({ ...body, principal: 'SMOKE-2' }, 'k1')).status,
    422
  );
  const stored = await (await get('/proxy/principals/SMOKE-1')).json();
  assert.equal(stored.purposes['loan-underwriting'].state, 'active');
  const out = await post({
    principal: 'SMOKE-1',
    actor: { type: 'principal' },
    channel: 'web',
    method: 'screen',
    choices: [{ purpose: 'partner-cross-sell', choice: 'decline' }],
  });
  assert.equal(out.status, 201);
  assert.equal(out.body.events[0].type, 'withdrawn');
  assert.equal(
    out.body.artefact.purposes['partner-cross-sell'].state,
    'withdrawn'
  );
  assert.equal(out.body.artefact.purposes['loan-underwriting'].state, 'active');
});

test('refusals reach the screens as the contract codes', async () => {
  const n = await notice();
  const base1 = {
    actor: { type: 'principal' },
    channel: 'web',
    method: 'screen',
    notice: ref(n),
  };
  const code = async b =>
    (await post({ ...base1, ...b })).body.errors?.map(e => e.code);
  assert.deepEqual(
    await code({
      principal: 'CHILD-0001',
      choices: [{ purpose: 'loan-offers-sms', choice: 'accept' }],
    }),
    ['guardian_required']
  );
  assert.deepEqual(
    await code({
      principal: 'SMOKE-3',
      choices: [
        { purpose: 'loan-offers-sms', choice: 'accept', preselected: true },
      ],
    }),
    ['preselection_not_allowed']
  );
  assert.deepEqual(
    await code({
      principal: 'SMOKE-3',
      notice: { ...ref(n), version: 4 },
      choices: [{ purpose: 'loan-offers-sms', choice: 'accept' }],
    }),
    ['notice_not_current']
  );
  const guardian = {
    actor: {
      type: 'guardian',
      id: 'G-1',
      verification: { method: 'digilocker', reference: 'r' },
    },
    child_or_ward: true,
    recorded_by: { subject: 'OP-1' },
  };
  assert.deepEqual(
    await code({
      ...guardian,
      principal: 'SMOKE-4',
      choices: [{ purpose: 'loan-offers-sms', choice: 'accept' }],
    }),
    ['child_barred']
  );
  assert.equal(
    (
      await post({
        ...base1,
        principal: 'SMOKE-5',
        choices: [{ purpose: 'loan-offers-sms', choice: 'decline' }],
      })
    ).status,
    201
  );
  assert.deepEqual(
    await code({
      principal: 'SMOKE-5',
      choices: [{ purpose: 'loan-offers-sms', choice: 'accept' }],
    }),
    ['reask_too_soon']
  );
  const bad = await post({
    ...base1,
    principal: 'SMOKE-6',
    notice: { ...ref(n), hash: `sha256:${'0'.repeat(64)}` },
    choices: [{ purpose: 'loan-offers-sms', choice: 'accept' }],
  });
  assert.equal(bad.status, 422);
});
