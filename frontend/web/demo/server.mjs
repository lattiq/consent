// Offline demo: a static server for web/ plus a fake of the three endpoints the screens call, behind
// the /proxy prefix a fiduciary's backend would expose. State lives in memory. Stdlib only.
//   node web/demo/server.mjs        then open http://127.0.0.1:8082
// This is a demo double of docs/design.md and api/openapi.yaml, not the real engine: it checks only what the screens exercise.
import { createServer } from 'node:http';
import { createHash, randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { readFileSync } from 'node:fs';
import { extname, join, normalize, sep } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const WEB = fileURLToPath(new URL('..', import.meta.url));
const REPO = fileURLToPath(new URL('../../../', import.meta.url));
const NOTICE_ID = 'onboarding',
  NOTICE_VERSION = 5,
  REASK_DAYS = 90;
const LANGS = ['en', 'hi'];

// Mirrors examples/lending/config.yaml (test/smoke.test.mjs checks the ids still match).
const ITEMS = {
  mobile: { en: 'Mobile number', hi: 'मोबाइल नंबर' },
  pan: { en: 'PAN', hi: 'पैन' },
  bank_statement: { en: 'Bank statement', hi: 'बैंक स्टेटमेंट' },
  credit_bureau_score: {
    en: 'Credit bureau score',
    hi: 'क्रेडिट ब्यूरो स्कोर',
  },
};
export const PURPOSES = [
  {
    id: 'loan-underwriting',
    version: 1,
    mandatory: true,
    basis: 'consent',
    days: null,
    items: ['pan', 'bank_statement', 'credit_bureau_score'],
    childBarred: true,
    label: { en: 'Loan underwriting', hi: 'ऋण अंडरराइटिंग' },
    description: {
      en: 'Assess your loan application using your PAN, bank statement and credit bureau score.',
      hi: 'आपके पैन, बैंक स्टेटमेंट और क्रेडिट ब्यूरो स्कोर से आपके ऋण आवेदन का मूल्यांकन करना।',
    },
    continues: {
      en: 'Records of a sanctioned loan are kept as required by RBI directions.',
      hi: 'स्वीकृत ऋण के रिकॉर्ड RBI निर्देशों के अनुसार रखे जाते हैं।',
    },
  },
  {
    id: 'account-servicing',
    version: 1,
    mandatory: true,
    basis: 'legitimate_use',
    clause: '7(a)',
    days: null,
    items: ['mobile'],
    childBarred: false,
    label: { en: 'Account servicing', hi: 'खाता सेवा' },
    description: {
      en: 'Send statements, repayment reminders and service messages to your mobile number.',
      hi: 'आपके मोबाइल नंबर पर स्टेटमेंट, पुनर्भुगतान अनुस्मारक और सेवा संदेश भेजना।',
    },
  },
  {
    id: 'loan-offers-sms',
    version: 3,
    mandatory: false,
    basis: 'consent',
    days: 365,
    items: ['mobile', 'credit_bureau_score'],
    childBarred: true,
    label: { en: 'Loan offers by SMS', hi: 'SMS पर ऋण ऑफ़र' },
    description: {
      en: 'Send pre-approved loan offers by SMS, chosen using your credit bureau score.',
      hi: 'आपके क्रेडिट ब्यूरो स्कोर के आधार पर चुने गए पूर्व-स्वीकृत ऑफ़र SMS से भेजना।',
    },
  },
  {
    id: 'partner-cross-sell',
    version: 1,
    mandatory: false,
    basis: 'consent',
    days: 180,
    items: ['mobile'],
    childBarred: true,
    label: { en: 'Partner offers', hi: 'पार्टनर ऑफ़र' },
    description: {
      en: 'Share your mobile number with our insurance partners so they can send you offers.',
      hi: 'हमारे बीमा पार्टनरों को आपका मोबाइल नंबर देना ताकि वे आपको ऑफ़र भेज सकें।',
    },
  },
];
const LINKS = {
  withdraw: '/manage.html',
  rights: 'https://acme-lending.example/privacy/rights',
  complain_to_board: 'https://dpb.gov.in/complaint',
};
const WORDS = {
  en: {
    mandatory: 'Yes',
    optional: 'No, optional',
    until_withdrawn: 'Until you withdraw',
    days: n => `${n} days`,
  },
  hi: {
    mandatory: 'हाँ',
    optional: 'नहीं, वैकल्पिक',
    until_withdrawn: 'जब तक आप वापस न लें',
    days: n => `${n} दिन`,
  },
};

// docs/design.md section 10: publish-time rendering, then normalise and hash.
const normalise = s =>
  s
    .normalize('NFC')
    .replace(/\r\n?/g, '\n')
    .replace(/[ \t]+$/gm, '')
    .replace(/\n*$/, '\n');
function renderNotice(lang) {
  const tpl = readFileSync(
    join(
      REPO,
      'backend/examples/lending/content/notices',
      lang,
      'onboarding.md'
    ),
    'utf8'
  );
  const w = WORDS[lang];
  const fixed = {
    fiduciary_name: 'Acme Lending Pvt Ltd',
    contact_name: 'Data Protection Officer',
    contact_email: 'dpo@acme-lending.example',
    notice_version: NOTICE_VERSION,
    withdraw_link: `http://127.0.0.1:8082${LINKS.withdraw}`,
    rights_link: LINKS.rights,
    board_link: LINKS.complain_to_board,
  };
  const fill = (s, vars) =>
    s.replace(/\{\{(\w+)\}\}/g, (_, k) => vars[k] ?? `{{${k}}}`);
  const text = fill(
    tpl.replace(
      /\{\{#purposes\}\}\n?([\s\S]*?)\{\{\/purposes\}\}\n?/,
      (_, block) =>
        PURPOSES.map(p =>
          fill(block, {
            purpose_name: p.label[lang],
            purpose_description: p.description[lang],
            data_items: p.items.map(i => ITEMS[i][lang]).join(', '),
            mandatory: p.mandatory ? w.mandatory : w.optional,
            validity: p.days ? w.days(p.days) : w.until_withdrawn,
          })
        ).join('')
    ),
    fixed
  );
  const norm = normalise(text);
  return {
    text: norm,
    hash: `sha256:${createHash('sha256').update(norm).digest('hex')}`,
  };
}

const json = (res, status, body, type = 'application/json') => {
  res.writeHead(status, { 'content-type': type, 'cache-control': 'no-store' });
  res.end(JSON.stringify(body));
};
const problem = (res, status, slug, title, errors) =>
  json(
    res,
    status,
    {
      type: `urn:lattiq:consent:problem:${slug}`,
      title,
      status,
      ...(errors && { errors }),
    },
    'application/problem+json'
  );

// The demo's world: the notice in every language, the people it knows, and the idempotent replies.
function newState() {
  const notices = Object.fromEntries(LANGS.map(l => [l, renderNotice(l)]));
  const people = new Map([['CHILD-0001', { child: true, rec: {} }]]);
  const seen = new Map();
  const who = id => {
    if (!people.has(id)) people.set(id, { child: false, rec: {} });
    return people.get(id);
  };
  const iso = d => new Date(d).toISOString();
  const t0 = Date.now();
  people.set('CUST-0042871', {
    child: false,
    rec: {
      'loan-underwriting': {
        state: 'active',
        since: iso(t0 - 30 * 864e5),
        channel: 'app',
      },
      'loan-offers-sms': {
        state: 'active',
        since: iso(t0 - 30 * 864e5),
        expires: iso(t0 + 335 * 864e5),
        channel: 'app',
      },
      'partner-cross-sell': {
        state: 'active',
        since: iso(t0 - 10 * 864e5),
        expires: iso(t0 + 170 * 864e5),
        channel: 'web',
      },
    },
  });
  return { notices, people, seen, who, iso };
}

function artefactOf({ who, iso }, id) {
  const p = who(id),
    purposes = {};
  for (const d of PURPOSES) {
    const r = p.rec[d.id];
    if (d.basis === 'legitimate_use')
      purposes[d.id] = {
        state: 'active',
        valid: true,
        basis: 'legitimate_use',
        legal_basis: 'legitimate_use',
        clause: d.clause,
      };
    else if (!r)
      purposes[d.id] = {
        state: 'never_asked',
        valid: false,
        reason: 'never_asked',
        legal_basis: 'consent',
      };
    else
      purposes[d.id] = {
        ...r,
        valid:
          r.state === 'active' || (r.state === 'withdrawn' && !!d.continues),
        basis: r.state === 'withdrawn' && d.continues ? 'law' : 'consent',
        legal_basis: 'consent',
        purpose_version: d.version,
        ...(r.state === 'withdrawn' &&
          d.continues && { continues_after_withdrawal: d.continues.en }),
      };
  }
  return {
    schema: 'consent-artefact/1',
    fiduciary: { id: 'acme-lending', name: 'Acme Lending Pvt Ltd' },
    principal: id,
    child_or_ward: p.child,
    as_of: iso(Date.now()),
    chain: { n: 0, head: null },
    config_version: 1,
    purposes,
    signature: 'demo-unsigned',
  };
}

function capture(state, res, body, key) {
  const { notices, seen, who, iso } = state;
  const refuse = errors =>
    problem(res, 409, 'capture_refused', 'Capture refused', errors);
  if (
    !body?.principal ||
    !Array.isArray(body.choices) ||
    !body.choices.length ||
    !body.actor?.type
  )
    return problem(res, 400, 'bad_request', 'Bad request');
  const sig = JSON.stringify(body);
  if (key && seen.has(key))
    return seen.get(key).sig === sig
      ? json(res, 201, seen.get(key).out)
      : problem(
          res,
          422,
          'idempotency_mismatch',
          'Idempotency key reused with a different body'
        );
  const person = who(body.principal);
  if (body.child_or_ward === true) person.child = true;
  if (
    (person.child && body.actor.type === 'principal') ||
    (body.actor.type === 'guardian' && body.child_or_ward !== true)
  )
    return refuse([{ code: 'guardian_required' }]);
  if (body.notice) {
    if (body.notice.id !== NOTICE_ID)
      return problem(res, 422, 'notice_unknown', 'Unknown notice');
    if (body.notice.version !== NOTICE_VERSION)
      return refuse([{ code: 'notice_not_current' }]);
    if (notices[body.notice.language]?.hash !== body.notice.hash)
      return problem(res, 422, 'notice_hash_mismatch', 'Notice hash mismatch');
  } else if (body.choices.some(c => c.choice === 'accept'))
    return problem(
      res,
      400,
      'bad_request',
      'A notice is required with an accept'
    );
  const errors = [],
    now = Date.now();
  for (const c of body.choices) {
    const d = PURPOSES.find(x => x.id === c.purpose);
    if (!d) return problem(res, 422, 'purpose_unknown', 'Unknown purpose');
    const prior = person.rec[c.purpose];
    if (c.preselected === true)
      errors.push({ purpose: c.purpose, code: 'preselection_not_allowed' });
    else if (c.choice === 'accept' && d.childBarred && person.child)
      errors.push({ purpose: c.purpose, code: 'child_barred' });
    else if (
      c.choice === 'accept' &&
      prior?.state === 'declined' &&
      Date.parse(prior.reask_after) > now
    )
      errors.push({
        purpose: c.purpose,
        code: 'reask_too_soon',
        reask_after: prior.reask_after,
      });
  }
  if (errors.length) return refuse(errors);
  const events = body.choices.map(c => {
    const d = PURPOSES.find(x => x.id === c.purpose),
      prior = person.rec[c.purpose];
    let type;
    if (c.choice === 'accept') {
      type = 'given';
      person.rec[c.purpose] = {
        state: 'active',
        since: iso(now),
        channel: body.channel,
        notice: body.notice,
        ...(d.days && { expires: iso(now + d.days * 864e5) }),
      };
    } else if (prior?.state === 'active' || prior?.state === 'superseded') {
      type = 'withdrawn';
      person.rec[c.purpose] = { ...prior, state: 'withdrawn' };
    } else {
      type = 'declined';
      person.rec[c.purpose] = {
        state: 'declined',
        since: iso(now),
        channel: body.channel,
        reask_after: iso(now + REASK_DAYS * 864e5),
      };
    }
    return {
      event_id: `evt_${randomUUID()}`,
      type,
      principal: body.principal,
      purpose: c.purpose,
      channel: body.channel,
      method: body.method,
      actor: body.actor,
      at: iso(now),
    };
  });
  const out = { events, artefact: artefactOf(state, body.principal) };
  if (key) seen.set(key, { sig, out });
  json(res, 201, out);
}

export function createDemo() {
  const state = newState();
  const { notices } = state;
  const readBody = req =>
    new Promise((ok, no) => {
      let s = '';
      req.on('data', c => {
        s += c;
        if (s.length > 1e6) req.destroy();
      });
      req.on('end', () => ok(s));
      req.on('error', no);
    });
  const TYPES = {
    '.html': 'text/html; charset=utf-8',
    '.js': 'text/javascript; charset=utf-8',
    '.mjs': 'text/javascript; charset=utf-8',
    '.css': 'text/css; charset=utf-8',
  };

  return async (req, res) => {
    const url = new URL(req.url, 'http://x');
    const path = decodeURIComponent(url.pathname);
    let m;
    try {
      if (
        req.method === 'GET' &&
        (m = path.match(/^\/proxy\/notices\/([\w-]+)$/))
      ) {
        const lang = url.searchParams.get('lang') ?? 'en';
        if (m[1] !== NOTICE_ID || !notices[lang])
          return problem(
            res,
            404,
            'not_found',
            'Notice not found in that language'
          );
        return json(res, 200, {
          id: NOTICE_ID,
          version: NOTICE_VERSION,
          language: lang,
          hash: notices[lang].hash,
          text: notices[lang].text,
          display_placeholders: [],
          purposes: PURPOSES.map(p => ({
            id: p.id,
            version: p.version,
            mandatory: p.mandatory,
            legal_basis: p.basis ?? 'consent',
            label: p.label[lang],
            description: p.description[lang],
            data_items: p.items.map(i => ITEMS[i][lang]),
          })),
          links: LINKS,
          languages: Object.keys(notices),
          policy: {
            preselect_optional: false,
            explicit_accept_mandatory: true,
          },
          current: true,
        });
      }
      if (req.method === 'POST' && path === '/proxy/captures') {
        let body = null;
        try {
          body = JSON.parse(await readBody(req));
        } catch {
          /* falls through to 400 */
        }
        return capture(state, res, body, req.headers['idempotency-key']);
      }
      if (
        req.method === 'GET' &&
        (m = path.match(/^\/proxy\/principals\/([\w.:@-]+)$/))
      )
        return json(res, 200, artefactOf(state, m[1]));
      if (req.method !== 'GET')
        return problem(res, 405, 'method_not_allowed', 'Method not allowed');
      const file = normalize(
        join(WEB, path === '/' ? 'demo/index.html' : path)
      );
      if (
        !file.startsWith(WEB + (WEB.endsWith(sep) ? '' : sep)) ||
        !TYPES[extname(file)] ||
        file.includes(`${sep}test${sep}`)
      )
        return problem(res, 404, 'not_found', 'Not found');
      res.writeHead(200, {
        'content-type': TYPES[extname(file)],
        'cache-control': 'no-store',
      });
      res.end(await readFile(file));
    } catch (e) {
      if (e.code === 'ENOENT')
        return problem(res, 404, 'not_found', 'Not found');
      problem(res, 500, 'internal', 'Internal error');
    }
  };
}

export function start({ port = 8082, host = '127.0.0.1' } = {}) {
  const server = createServer(createDemo());
  return new Promise(ok => server.listen(port, host, () => ok(server)));
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href
) {
  const server = await start({ port: Number(process.env.PORT ?? 8082) });
  const { port } = server.address();
  console.log(
    `Consent demo on http://127.0.0.1:${port}/  (notice)\n  http://127.0.0.1:${port}/demo/banner.html  (cookie banner)\n  http://127.0.0.1:${port}/manage.html  (manage and withdraw)`
  );
}
