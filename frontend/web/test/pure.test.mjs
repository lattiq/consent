import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  LANGUAGES,
  STRINGS,
  buildCapture,
  describeProblem,
  fetchNotice,
  fillPlaceholders,
  initialChoices,
  isRtl,
  keyer,
  languageOptions,
  missingPlaceholders,
  postCapture,
  purposeHtml,
  renderMarkdown,
  consentPurposes,
  noticeLanguages,
  safeUrl,
} from '../consent-notice.js';
import { BANNER, consent, firstLayerHtml } from '../consent-banner.js';
import { MANAGE, rowHtml } from '../consent-manage.js';

const HASH = `sha256:${'ab'.repeat(32)}`;
const notice = {
  id: 'onboarding',
  version: 5,
  language: 'hi',
  hash: HASH,
  extra: 'ignored',
};
const purpose = {
  id: 'loan-offers-sms',
  label: 'Offers',
  description: 'Offers by SMS',
  data_items: ['Mobile number'],
  mandatory: false,
};

test('markdown: escapes every character of input', () => {
  const html = renderMarkdown(
    '# <script>alert(1)</script>\n\n<img src=x onerror=alert(1)> **b"old**'
  );
  assert.ok(!html.includes('<script>') && !html.includes('<img'));
  assert.match(html, /&lt;script&gt;/);
  assert.match(html, /<strong>b&quot;old<\/strong>/);
});

test('markdown: headings are demoted, lists and paragraphs', () => {
  const html = renderMarkdown(
    '# Title\n\nline one\nline two\n\n- a\n- b\n\n1. x\n2. y\n\n*Notice version 5*'
  );
  assert.match(html, /<h2>Title<\/h2>/);
  assert.match(html, /<p>line one line two<\/p>/);
  assert.match(html, /<ul><li>a<\/li><li>b<\/li><\/ul>/);
  assert.match(html, /<ol><li>x<\/li><li>y<\/li><\/ol>/);
  assert.match(html, /<p><em>Notice version 5<\/em><\/p>/);
});

test('markdown: only http(s) links become anchors; bare URLs lose trailing punctuation', () => {
  const html = renderMarkdown(
    '[bad](javascript:alert(1)) [ok](https://a.example/x?a=1&b=2) see https://b.example/p.'
  );
  assert.ok(!/href="javascript/.test(html));
  assert.match(html, /href="https:\/\/a\.example\/x\?a=1&amp;b=2"/);
  assert.match(
    html,
    /<a href="https:\/\/b\.example\/p" rel="noopener noreferrer">https:\/\/b\.example\/p<\/a>\./
  );
});

test('markdown: a URL cannot break out of its attribute', () => {
  const html = renderMarkdown('https://x.example/"onmouseover="alert(1)');
  assert.ok(
    !/ onmouseover=/.test(html.replace(/&quot;/g, '')) ||
      html.includes('&quot;')
  );
  assert.ok(!html.includes('"onmouseover'));
});

test('display placeholders: filled after rendering, escaped, hash untouched', () => {
  const html = fillPlaceholders(
    renderMarkdown(
      'Consent for {{child_name}} given {{original_consent_date}}.'
    ),
    { child_name: '<b>Asha</b>', original_consent_date: '1 March 2024' }
  );
  assert.match(html, /&lt;b&gt;Asha&lt;\/b&gt; given 1 March 2024/);
  assert.deepEqual(
    missingPlaceholders(['child_name', 'original_consent_date'], {
      child_name: 'Asha',
    }),
    ['original_consent_date']
  );
});

test('capture body: exact shape, notice reference passed through verbatim', () => {
  const body = buildCapture({
    principal: 'CUST-1',
    channel: 'web',
    notice,
    choices: [
      { purpose: 'a', choice: 'accept' },
      { purpose: 'b', choice: 'decline', preselected: true },
    ],
  });
  assert.deepEqual(body, {
    principal: 'CUST-1',
    actor: { type: 'principal' },
    channel: 'web',
    method: 'screen',
    notice: { id: 'onboarding', version: 5, language: 'hi', hash: HASH },
    choices: [
      { purpose: 'a', choice: 'accept', preselected: false },
      { purpose: 'b', choice: 'decline', preselected: true },
    ],
  });
});

test('capture body: staff-assisted, guardian and privacy policy hash', () => {
  const body = buildCapture({
    principal: 'CUST-2',
    childOrWard: true,
    recordedBy: 'OP-117',
    channel: 'branch',
    method: 'read_aloud',
    actor: {
      type: 'guardian',
      id: 'CUST-3',
      verification: {
        method: 'digilocker',
        place: 'PUN-04',
        reference: 'DL-7F3A9',
      },
    },
    notice: { ...notice, privacy_policy_hash: `sha256:${'cd'.repeat(32)}` },
    choices: [{ purpose: 'a', choice: 'accept' }],
    custom: { branch_code: 'PUN-04' },
  });
  assert.equal(body.child_or_ward, true);
  assert.deepEqual(body.recorded_by, { subject: 'OP-117' });
  assert.equal(body.actor.verification.reference, 'DL-7F3A9');
  assert.equal(body.notice.privacy_policy_hash, `sha256:${'cd'.repeat(32)}`);
  assert.deepEqual(body.custom, { branch_code: 'PUN-04' });
  assert.ok(
    !(
      'recorded_by' in
      buildCapture({
        principal: 'x',
        channel: 'web',
        choices: [{ purpose: 'a', choice: 'decline' }],
      })
    )
  );
});

test('language and direction', () => {
  assert.equal(LANGUAGES.length, 23);
  assert.deepEqual(['ur', 'ks', 'sd', 'UR', 'ur-IN'].map(isRtl), [
    true,
    true,
    true,
    true,
    true,
  ]);
  assert.deepEqual(['en', 'hi', 'mai', 'sat'].map(isRtl), [
    false,
    false,
    false,
    false,
  ]);
  const opts = languageOptions();
  assert.equal(new Set(opts.map(o => o.code)).size, 23);
  assert.ok(opts.every(o => o.name));
});

test('every refusal code becomes a plain sentence without codes or ids', () => {
  const problem = {
    type: 'urn:lattiq:consent:problem:capture_refused',
    title: 'Capture refused',
    status: 409,
    errors: [
      { code: 'guardian_required' },
      { purpose: 'p1', code: 'child_barred' },
      { code: 'notice_not_current' },
      {
        purpose: 'p1',
        code: 'reask_too_soon',
        reask_after: '2026-12-01T00:00:00+05:30',
      },
      { purpose: 'p1', code: 'preselection_not_allowed' },
      { purpose: 'p2', code: 'purpose_retired' },
    ],
  };
  const out = describeProblem(409, problem, {
    labels: { p1: 'Offers by SMS', p2: 'Old thing' },
  });
  assert.equal(out.length, 6);
  for (const m of out) assert.ok(!/_|urn:|409/.test(m), m);
  assert.ok(out.some(m => m.includes('Offers by SMS') && m.includes('2026')));
  assert.ok(out.some(m => /guardian/.test(m)));
});

test('other problems: status mapping and no leakage of server detail', () => {
  assert.match(describeProblem(0, null)[0], /not available/);
  assert.match(
    describeProblem(503, {
      type: 'urn:lattiq:consent:problem:unavailable',
      detail: 'db down',
    })[0],
    /not available/
  );
  assert.match(describeProblem(403, null)[0], /not allowed/);
  assert.match(
    describeProblem(409, { type: 'urn:lattiq:consent:problem:in_progress' })[0],
    /still being saved/
  );
  assert.match(
    describeProblem(422, {
      type: 'urn:lattiq:consent:problem:notice_hash_mismatch',
    })[0],
    /changed/
  );
  assert.equal(
    describeProblem(418, { type: 'x', detail: 'secret' })[0],
    STRINGS.generic
  );
});

test('choices: nothing pre-selected by default; mandatory never pre-selected', () => {
  const ps = [purpose, { ...purpose, id: 'm', mandatory: true }];
  assert.equal(initialChoices({ purposes: ps }, ps).size, 0);
  assert.equal(
    initialChoices({ policy: { preselect_optional: false } }, ps).size,
    0
  );
  const on = initialChoices({ policy: { preselect_optional: true } }, ps);
  assert.deepEqual([...on.keys()], ['loan-offers-sms']);
  assert.equal(on.get('loan-offers-sms').preselected, true);
});

test('purpose controls: no tick, and accept and decline are the same markup', () => {
  const html = purposeHtml(purpose, undefined, STRINGS);
  assert.ok(!/\bchecked\b/.test(html));
  const [accept, decline] = html.match(/<label class="opt">.*?<\/label>/g);
  assert.equal(
    accept.replace('accept', 'X').replace('Accept', 'Y'),
    decline.replace('decline', 'X').replace('Decline', 'Y')
  );
  assert.ok(accept.indexOf('Accept') < html.indexOf('Decline'));
  assert.equal(
    (purposeHtml(purpose, 'decline', STRINGS).match(/checked/g) ?? []).length,
    1
  );
});

test('banner first layer: Accept all, Reject all, Choose with identical style; nothing granted before a choice', () => {
  const html = firstLayerHtml({ ...STRINGS, ...BANNER });
  const buttons = html.match(/<button[^>]*>/g);
  assert.equal(buttons.length, 3);
  assert.deepEqual(
    new Set(buttons.map(b => b.replace(/data-act="\w+"/, ''))).size,
    1
  );
  assert.ok(!buttons.some(b => /class=/.test(b)));
  for (const w of ['Accept all', 'Reject all', 'Choose'])
    assert.ok(html.includes(w));
  assert.equal(consent.granted('loan-offers-sms'), false);
});

test('manage row: withdraw is one tap plus one confirm; legitimate use has no button', () => {
  const t = { ...STRINGS, ...MANAGE };
  const active = {
    state: 'active',
    valid: true,
    basis: 'consent',
    legal_basis: 'consent',
    since: '2026-09-01T09:00:00+05:30',
    expires: '2027-09-01T09:00:00+05:30',
  };
  const first = rowHtml('p', active, { t, name: 'Offers', asking: false });
  assert.equal((first.match(/<button/g) ?? []).length, 1);
  assert.match(first, /data-act="ask"/);
  const asking = rowHtml('p', active, { t, name: 'Offers', asking: true });
  assert.match(asking, /data-act="confirm"/);
  assert.match(asking, /data-act="keep"/);
  assert.ok(
    !/<button/.test(
      rowHtml(
        'a',
        {
          state: 'active',
          valid: true,
          basis: 'legitimate_use',
          legal_basis: 'legitimate_use',
          clause: '7(a)',
        },
        { t, name: 'Servicing', asking: false }
      )
    )
  );
  assert.ok(
    !/<button/.test(
      rowHtml(
        'p',
        { ...active, state: 'withdrawn', valid: false },
        { t, name: 'Offers', asking: false }
      )
    )
  );
});

test('network: notice fetch adds lang; capture sends idempotency key; same body reuses it', async () => {
  const calls = [];
  const fetchFn = async (url, init) => {
    calls.push({ url: String(url), init });
    return { ok: true, status: 201, json: async () => ({ ok: 1, hash: HASH }) };
  };
  const n = await fetchNotice('/proxy/notices/onboarding?x=1', 'ur', fetchFn);
  assert.equal(n.hash, HASH);
  assert.match(calls[0].url, /lang=ur/);
  assert.match(calls[0].url, /x=1/);
  const key = keyer(),
    body = { a: 1 };
  const k1 = key(body);
  assert.equal(key({ a: 1 }), k1);
  assert.notEqual(key({ a: 2 }), k1);
  await postCapture('/c', body, { key: k1, fetchFn });
  assert.equal(calls[1].init.headers['idempotency-key'], k1);
  assert.equal(calls[1].init.headers['content-type'], 'application/json');
  assert.deepEqual(JSON.parse(calls[1].init.body), body);
});

test('network: failures surface as a refusal-free result', async () => {
  const down = await postCapture(
    '/c',
    {},
    {
      key: 'k',
      fetchFn: async () => {
        throw new TypeError('offline');
      },
    }
  );
  assert.deepEqual([down.ok, down.status], [false, 0]);
  const refused = await postCapture(
    '/c',
    {},
    {
      key: 'k',
      fetchFn: async () => ({
        ok: false,
        status: 409,
        json: async () => ({
          type: 'urn:lattiq:consent:problem:capture_refused',
          errors: [],
        }),
      }),
    }
  );
  assert.equal(refused.status, 409);
  await assert.rejects(
    fetchNotice('/n', 'xx', async () => ({ ok: false, status: 404 })),
    { status: 404 }
  );
});

test('links: only http, https and mailto hrefs are used', () => {
  for (const ok of [
    'https://a.example/x',
    'http://a.example',
    'mailto:dpo@a.example',
    '/privacy',
  ])
    assert.equal(safeUrl(ok), ok);
  for (const bad of [
    'javascript:alert(1)',
    'JaVaScRiPt:alert(1)',
    'data:text/html,x',
    'vbscript:x',
    '',
  ])
    assert.equal(safeUrl(bad), null, bad);
  assert.equal(safeUrl(undefined), null);
});

test('manage row: a child or ward is pointed to a guardian instead of a Withdraw button', () => {
  const t = { ...STRINGS, ...MANAGE };
  const active = {
    state: 'active',
    valid: true,
    basis: 'consent',
    legal_basis: 'consent',
  };
  const html = rowHtml('p', active, {
    t,
    name: 'Offers',
    asking: false,
    childOrWard: true,
  });
  assert.ok(!/<button/.test(html));
  assert.ok(html.includes(MANAGE.askGuardian));
  assert.ok(
    rowHtml('p', active, {
      t: { ...t, askGuardian: 'Bitte Eltern fragen' },
      name: 'Offers',
      asking: false,
      childOrWard: true,
    }).includes('Bitte Eltern fragen')
  );
});

test('notice response: languages and legal_basis are used, attributes override', () => {
  const ps = [
    { id: 'a', legal_basis: 'consent' },
    { id: 'b', legal_basis: 'legitimate_use' },
    { id: 'c' },
  ];
  assert.deepEqual(
    consentPurposes(ps).map(p => p.id),
    ['a', 'c']
  );
  assert.deepEqual(
    consentPurposes(ps, ['c']).map(p => p.id),
    ['c']
  );
  assert.deepEqual(noticeLanguages({ languages: ['en', 'hi'] }), ['en', 'hi']);
  assert.deepEqual(noticeLanguages({ languages: ['en', 'hi'] }, 'en, ta'), [
    'en',
    'ta',
  ]);
  assert.deepEqual(noticeLanguages({}), LANGUAGES);
});

test('language options survive a malformed language code', () => {
  const options = languageOptions(['hi', 'not a code!'], 'en');
  assert.deepEqual(
    options.map(o => o.code),
    ['hi', 'not a code!']
  );
  assert.equal(options[1].name, 'not a code!');
});
