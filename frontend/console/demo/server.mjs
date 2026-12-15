// Offline demo: serves console/ and a fake /v1 built from the examples in api/openapi.yaml. In-memory, stdlib only.
//   node console/demo/server.mjs        then open http://127.0.0.1:8083
// A demo double, not the engine: it checks nothing about tokens, and /evidence/verify only checks the document shape.
import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';
import { extname, join, normalize, sep } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ROOT = fileURLToPath(new URL('..', import.meta.url)).replace(
  /[\\/]+$/,
  ''
);
const HEAD = `sha256:${'3d1e9b7c5a2f8e6d4c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a1f0e9d'}`;
const NOTICE = {
  id: 'onboarding',
  version: 5,
  language: 'hi',
  hash: `sha256:${'9f2c4a1b0e7d6c5b4a3928170f6e5d4c3b2a19087f6e5d4c3b2a19087f6e41a0'}`,
};
const ago = minutes =>
  new Date(Date.now() - minutes * 60000)
    .toISOString()
    .replace(/\.\d+Z$/, '+00:00');

const STATS = {
  as_of: ago(15),
  config_version: 7,
  purposes: {
    'loan-offers-sms': {
      by_state: {
        active: 812340,
        declined: 120011,
        withdrawn: 9120,
        expired: 3100,
        superseded: 42000,
      },
      stale_notice: 1200,
      notice_pending: 0,
      expiring_within_reminder: 6400,
      needs_reconsent: 42000,
    },
    'partner-cross-sell': {
      by_state: {
        active: 5200,
        declined: 800,
        withdrawn: 40,
        expired: 12,
        superseded: 0,
      },
      stale_notice: 0,
      notice_pending: 14,
      expiring_within_reminder: 90,
      needs_reconsent: 0,
    },
  },
  channels_30d: {
    app: { given: 51000, declined: 8000, withdrawn: 900 },
    branch: { given: 12000, declined: 300, withdrawn: 20 },
  },
  unacknowledged: { 'sms-campaigns': 3, 'partner-gateway': 0 },
};
const SYSTEMS = {
  head: 90412,
  items: [
    {
      system: 'sms-campaigns',
      purposes: ['loan-offers-sms'],
      cursor: 90380,
      last_read_at: ago(1),
      lag: 32,
      unacknowledged: { total: 3, overdue: 1, oldest_at: ago(133) },
    },
    {
      system: 'partner-gateway',
      purposes: ['partner-cross-sell'],
      cursor: 90412,
      last_read_at: ago(2),
      lag: 0,
      unacknowledged: { total: 0, overdue: 0, oldest_at: null },
    },
    {
      system: 'notifier',
      purposes: ['loan-offers-sms', 'partner-cross-sell'],
      cursor: null,
      last_read_at: null,
      lag: 90412,
      unacknowledged: { total: 0, overdue: 0, oldest_at: null },
    },
  ],
};
const PRINCIPALS = Array.from({ length: 7 }, (_, i) => ({
  principal: `CUST-${String(42871 + i).padStart(7, '0')}`,
  state: [
    'active',
    'active',
    'superseded',
    'expired',
    'declined',
    'withdrawn',
    'active',
  ][i],
  purpose_version: 3,
  expires: '2027-09-01T09:00:00+05:30',
  ...(i === 2 ? { grace_ends: '2026-11-01T00:00:00+05:30' } : {}),
}));
const ARTEFACT = principal => ({
  schema: 'consent-artefact/1',
  fiduciary: { id: 'acme-lending', name: 'Acme Lending Pvt Ltd' },
  principal,
  child_or_ward: false,
  as_of: ago(0),
  chain: { n: 4, head: HEAD },
  config_version: 7,
  purposes: {
    'loan-offers-sms': {
      label: 'SMS पर ऋण ऑफ़र',
      state: 'active',
      valid: true,
      basis: 'consent',
      until: '2027-09-01T09:00:00+05:30',
      legal_basis: 'consent',
      purpose_version: 3,
      notice: NOTICE,
      since: '2026-09-01T09:00:00+05:30',
      expires: '2027-09-01T09:00:00+05:30',
      channel: 'app',
      stale_notice: false,
      notice_pending: false,
    },
    'account-servicing': {
      label: 'खाता सेवा',
      state: 'active',
      valid: true,
      basis: 'legitimate_use',
      legal_basis: 'legitimate_use',
      clause: '7(a)',
    },
    'partner-cross-sell': {
      label: 'पार्टनर ऑफ़र',
      state: 'superseded',
      valid: true,
      basis: 'consent',
      until: '2026-11-01T00:00:00+05:30',
      legal_basis: 'consent',
      purpose_version: 1,
      grace_ends: '2026-11-01T00:00:00+05:30',
      since: '2026-03-10T12:00:00+05:30',
      channel: 'web',
      stale_notice: false,
      notice_pending: false,
    },
  },
  signature: 'eyJhbGciOiJFZERTQSJ9..c2lnbmF0dXJl',
});
const EVENTS = principal =>
  [
    {
      type: 'given',
      purpose: 'partner-cross-sell',
      purpose_version: 1,
      choice: 'accept',
      channel: 'web',
      system: 'mobile-app',
      at: '2026-03-10T12:00:00+05:30',
      config_version: 3,
    },
    {
      type: 'superseded',
      purpose: 'partner-cross-sell',
      purpose_version: 1,
      system: 'notifier',
      at: '2026-09-01T08:00:00+05:30',
      config_version: 6,
      grace_ends: '2026-11-01T00:00:00+05:30',
    },
    {
      type: 'given',
      purpose: 'loan-offers-sms',
      purpose_version: 3,
      choice: 'accept',
      channel: 'branch',
      system: 'branch-tablet-app',
      at: '2026-09-01T09:00:00+05:30',
      config_version: 6,
      actor: { type: 'operator', id: 'OP-117' },
    },
    {
      type: 'message',
      template: 'consent_given',
      to_system: 'notifier',
      system: 'notifier',
      at: '2026-09-01T09:00:05+05:30',
      config_version: 6,
    },
  ].map((e, i) => ({
    id: `019254e8-7b1c-7d2e-9f30-4a5b6c7d8e0${i}`,
    principal,
    n: i + 1,
    prev: i ? HEAD : null,
    ...e,
  }));
const CHECKS = [
  {
    at: ago(5),
    system: 'sms-campaigns',
    purpose: 'loan-offers-sms',
    valid: true,
  },
  {
    at: ago(90),
    system: 'partner-gateway',
    purpose: 'partner-cross-sell',
    valid: true,
  },
  {
    at: ago(2000),
    system: 'partner-gateway',
    purpose: 'partner-cross-sell',
    valid: false,
    reason: 'superseded',
  },
];
const VERSIONS = [7, 6, 5].map(version => ({
  version,
  hash: `sha256:${String(version).repeat(64)}`,
  published_at: `2026-0${version + 2}-01T10:00:00+05:30`,
  published_by: 'compliance@acme-lending.example',
}));
const CONFIG = version => ({
  ...VERSIONS.find(v => v.version === version),
  config: {
    policy: {
      defaults: 'dpdpa',
      preselect_optional: false,
      reask_after_decline_days: 90,
      superseded_grace_days: 30,
      expiry_reminder_days: 30,
    },
    purposes: [
      {
        id: 'loan-offers-sms',
        version: 3,
        label: { en: 'Loan offers by SMS' },
        legal_basis: 'consent',
        mandatory: false,
        validity: 'P365D',
        data_items: ['mobile', 'credit_bureau_score'],
        systems: ['sms-campaigns'],
        status: 'live',
      },
      {
        id: 'account-servicing',
        version: 1,
        label: { en: 'Account servicing' },
        legal_basis: 'legitimate_use',
        clause: '7(a)',
        mandatory: true,
        validity: null,
        data_items: ['mobile'],
        systems: ['sms-campaigns'],
        status: 'live',
      },
    ],
  },
  notices: {
    onboarding: {
      5: {
        en: {
          text: '# Your data\n\nWe use your mobile number for loan offers.',
          hash: NOTICE.hash,
        },
      },
    },
  },
  messages: {},
});

const send = (res, status, body, type = 'application/json') => {
  res.writeHead(status, { 'content-type': type, 'cache-control': 'no-store' });
  res.end(JSON.stringify(body));
};
const problem = (res, status, title) =>
  send(
    res,
    status,
    {
      type: `urn:lattiq:consent:problem:${title.toLowerCase().replace(/\W+/g, '_')}`,
      title,
      status,
    },
    'application/problem+json'
  );
const page = (items, url, size) => {
  const at = Number(url.searchParams.get('cursor') ?? 0);
  const end = at + size;
  return {
    items: items.slice(at, end),
    next_cursor: end < items.length ? String(end) : null,
  };
};
const body = req =>
  new Promise(ok => {
    const parts = [];
    req.on('data', c => parts.push(c));
    req.on('end', () => ok(Buffer.concat(parts).toString()));
  });

async function api(req, res, url) {
  const path = url.pathname.slice('/v1'.length);
  let m;
  if (req.method === 'GET' && path === '/stats') return send(res, 200, STATS);
  if (req.method === 'GET' && path === '/systems')
    return send(res, 200, SYSTEMS);
  if (req.method === 'GET' && path === '/principals') {
    const purpose = url.searchParams.get('purpose'),
      state = url.searchParams.get('state');
    if (!purpose) return problem(res, 400, 'Bad request');
    return send(res, 200, {
      as_of: ago(0),
      ...page(
        PRINCIPALS.filter(p => !state || p.state === state),
        url,
        3
      ),
    });
  }
  if (
    req.method === 'GET' &&
    (m = /^\/principals\/([^/]+)(\/events|\/checks|\/evidence)?$/.exec(path))
  ) {
    const id = decodeURIComponent(m[1]);
    if (id === 'unknown') return problem(res, 404, 'Not found');
    if (m[2] === '/events') return send(res, 200, page(EVENTS(id), url, 3));
    if (m[2] === '/checks') return send(res, 200, page(CHECKS, url, 2));
    if (m[2] === '/evidence') {
      const withChecks = url.searchParams.get('checks') === 'true';
      return send(res, 200, {
        schema: 'consent-evidence/1',
        exported_at: ago(0),
        fiduciary: ARTEFACT(id).fiduciary,
        principal: id,
        chain: ARTEFACT(id).chain,
        config_versions: [],
        notices: [],
        events: EVENTS(id),
        ...(withChecks ? { checks: CHECKS } : {}),
        artefact: ARTEFACT(id),
        signature: 'eyJhbGciOiJFZERTQSJ9..c2lnbmF0dXJl',
      });
    }
    return send(res, 200, ARTEFACT(id));
  }
  if (req.method === 'POST' && path === '/evidence/verify') {
    let doc;
    try {
      doc = JSON.parse(await body(req));
    } catch {
      return problem(res, 400, 'Bad request');
    }
    const checks = [
      'signature',
      'event_hashes',
      'chain_links',
      'chain_head',
      'artefact_signature',
      'notice_hashes',
      'artefact_derivation',
    ];
    const ok = doc.schema === 'consent-evidence/1';
    return send(res, 200, {
      ok,
      checks,
      failures: ok
        ? []
        : [
            {
              check: 'signature',
              message: 'not a consent-evidence/1 document',
            },
          ],
    });
  }
  if (req.method === 'GET' && path === '/config/versions')
    return send(res, 200, { items: VERSIONS });
  if (
    req.method === 'GET' &&
    (m = /^\/config\/versions\/(current|\d+)$/.exec(path))
  ) {
    const found = CONFIG(m[1] === 'current' ? 7 : Number(m[1]));
    return found.version
      ? send(res, 200, found)
      : problem(res, 404, 'Not found');
  }
  return problem(res, 404, 'Not found');
}

const TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
};

// The console loads only its own scripts and styles and calls only its own origin.
// A deployment that points apiBase at another origin must add that origin to connect-src.
export const CSP =
  "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

export function createDemo() {
  return async (req, res) => {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname.startsWith('/v1/')) return api(req, res, url);
    const rel = normalize(
      decodeURIComponent(url.pathname === '/' ? '/index.html' : url.pathname)
    );
    const file = join(ROOT, rel);
    const type = TYPES[extname(file)];
    if (
      !type ||
      !file.startsWith(ROOT + sep) ||
      rel.split(sep).includes('demo') ||
      rel.split(sep).includes('test')
    )
      return problem(res, 404, 'Not found');
    try {
      const data = await readFile(file);
      res.writeHead(200, {
        'content-type': type,
        'cache-control': 'no-store',
        'content-security-policy': CSP,
      });
      res.end(data);
    } catch {
      problem(res, 404, 'Not found');
    }
  };
}

export function start(port = 8083, host = '127.0.0.1') {
  const server = createServer(createDemo());
  return new Promise(ok => server.listen(port, host, () => ok(server)));
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  const server = await start(Number(process.env.PORT ?? 8083));
  console.log(
    `Consent console demo on http://127.0.0.1:${server.address().port}`
  );
}
