// Every template in the console, fed hostile strings in every field the API can return. The check is
// on the parsed DOM: no element or attribute the markup did not intend may exist.
import assert from 'node:assert/strict';
import { test } from 'node:test';

import { JSDOM } from 'jsdom';

import {
  artefactHtml,
  checksHtml,
  consentsHtml,
  eventsHtml,
  overviewHtml,
  pagerHtml,
  systemsHtml,
  verifyHtml,
  versionHtml,
  versionsHtml,
} from '../views.js';

const P = `"'><svg/onload=alert(1)>`;
const FORBIDDEN_TAGS = new Set([
  'SVG',
  'IMG',
  'SCRIPT',
  'IFRAME',
  'OBJECT',
  'EMBED',
  'LINK',
  'META',
  'BASE',
]);
const URL_ATTRS = new Set(['href', 'src', 'action', 'formaction', 'srcdoc']);

function assertInert(root, where) {
  for (const node of root.querySelectorAll('*')) {
    assert.ok(
      !FORBIDDEN_TAGS.has(node.tagName.toUpperCase()),
      `${where}: <${node.tagName}> injected`
    );
    for (const { name, value } of node.attributes) {
      assert.ok(!name.startsWith('on'), `${where}: ${name} attribute injected`);
      assert.ok(
        !URL_ATTRS.has(name) || !/^\s*javascript:/i.test(value),
        `${where}: javascript: URL in ${name}`
      );
    }
  }
}

const parse = html => {
  const { document } = new JSDOM(`<body>${html}</body>`).window;
  return document.body;
};
const check = (name, html, shown = true) => {
  const body = parse(html);
  assertInert(body, name);
  if (shown)
    assert.ok(body.textContent.includes(P), `${name}: payload shown as text`);
};

const stats = {
  as_of: P,
  config_version: P,
  purposes: {
    [P]: {
      by_state: { [P]: 5 },
      stale_notice: 1,
      notice_pending: 1,
      expiring_within_reminder: 1,
      needs_reconsent: 1,
    },
  },
  channels_30d: { [P]: { [P]: 3 } },
  unacknowledged: { [P]: 2 },
};
const system = {
  system: P,
  purposes: [P],
  cursor: 3,
  lag: 1,
  last_read_at: P,
  unacknowledged: { total: 2, overdue: 1, oldest_at: P },
};
const purposeEntry = {
  label: P,
  state: P,
  valid: false,
  reason: P,
  legal_basis: P,
  clause: P,
  purpose_version: P,
  channel: P,
  since: P,
  until: P,
  expires: P,
  notice_pending: true,
  stale_notice: true,
};

test('overview, systems, consents and pager', () => {
  check('overview', overviewHtml(stats));
  check('systems', systemsHtml({ head: 9, items: [system] }));
  const row = {
    principal: P,
    state: P,
    purpose_version: P,
    expires: P,
    grace_ends: P,
  };
  check(
    'consents',
    consentsHtml(
      { as_of: P, items: [row] },
      { purpose: P, state: P, notice_pending: true, stale_notice: true },
      [P],
      pagerHtml(true, true, P)
    )
  );
  check(
    'consents filter form',
    consentsHtml(null, { purpose: P, state: P }, [P], ''),
    false
  );
});

test('artefact, events, checks and verification', () => {
  check(
    'artefact',
    artefactHtml({
      principal: P,
      child_or_ward: true,
      as_of: P,
      config_version: P,
      chain: { n: 1, head: P },
      purposes: { [P]: purposeEntry },
    })
  );
  check(
    'events',
    eventsHtml([
      {
        n: P,
        type: P,
        at: P,
        system: P,
        purpose: P,
        purpose_version: P,
        choice: P,
        channel: P,
        actor: { type: P, id: P },
        stale_notice: true,
        template: P,
        to_system: P,
      },
    ])
  );
  check(
    'checks',
    checksHtml([{ at: P, system: P, purpose: P, valid: false, reason: P }])
  );
  check(
    'verify',
    verifyHtml({
      ok: false,
      checks: [P],
      failures: [{ check: P, message: P, event_id: P }],
    })
  );
});

test('config versions and one version', () => {
  const version = {
    version: P,
    hash: P,
    published_at: P,
    published_by: P,
  };
  check('versions', versionsHtml({ items: [version] }, P));
  check(
    'version',
    versionHtml({
      ...version,
      config: {
        policy: { [P]: P },
        purposes: [
          {
            id: P,
            version: P,
            label: { en: P },
            legal_basis: P,
            clause: P,
            mandatory: false,
            validity: P,
            data_items: [P],
            systems: [P],
            status: P,
          },
        ],
      },
      notices: { [P]: { [P]: { [P]: { hash: P, text: P } } } },
    })
  );
});

// The screens in app.js build their own markup around these builders: the lookup form, the load-more
// button and the error line. Run the real app against a hostile API to cover them.
test('app screens: person, errors, config and consents stay inert', async () => {
  const dom = new JSDOM(
    `<body>
      <nav class="main"><a href="#/overview">Overview</a></nav>
      <form id="token-form"><input id="token"><span id="token-state"></span>
        <button id="token-clear" type="button"></button></form>
      <p id="status"></p><main id="view"></main></body>`,
    { url: 'https://app.example/#/person/x' }
  );
  const { window } = dom;
  Object.assign(globalThis, {
    window,
    document: window.document,
    location: window.location,
    sessionStorage: window.sessionStorage,
    addEventListener: window.addEventListener.bind(window),
    FormData: window.FormData,
  });
  const page = { items: [], next_cursor: P };
  const routes = {
    '/v1/stats': stats,
    '/v1/principals/x': {
      principal: P,
      child_or_ward: false,
      as_of: P,
      config_version: P,
      chain: { n: 1, head: P },
      purposes: { [P]: purposeEntry },
    },
    '/v1/principals/x/events': {
      items: [{ n: 1, type: P, at: P, system: P }],
      next_cursor: P,
    },
    '/v1/principals/x/checks': { ...page },
    '/v1/principals': {
      as_of: P,
      items: [
        {
          principal: P,
          state: P,
          purpose_version: P,
          expires: P,
          grace_ends: P,
        },
      ],
      next_cursor: P,
    },
    '/v1/config/versions': {
      items: [{ version: 7, hash: P, published_at: P, published_by: P }],
    },
    '/v1/config/versions/current': {
      version: 7,
      hash: P,
      published_at: P,
      published_by: P,
      config: {},
    },
  };
  globalThis.fetch = async url => {
    const path = decodeURIComponent(
      new URL(url, 'https://app.example/').pathname
    ).replace(P, 'x');
    if (path === '/config.json') return new Response('{}', { status: 404 });
    if (path === '/v1/systems')
      return new Response(
        JSON.stringify({
          type: P,
          title: P,
          detail: P,
          status: 500,
        }),
        { status: 500 }
      );
    const body = routes[path];
    return new Response(JSON.stringify(body ?? { items: [] }), {
      status: body ? 200 : 404,
    });
  };

  await import('../app.js');
  const view = document.getElementById('view');
  const go = async (hash, ready) => {
    window.location.hash = hash;
    window.dispatchEvent(new window.HashChangeEvent('hashchange'));
    for (let i = 0; i < 200 && !ready(); i++)
      await new Promise(r => setTimeout(r, 5));
    assert.ok(ready(), `${hash}: screen did not render`);
  };

  await go('#/person/x', () => view.querySelector('[data-more=events]'));
  assert.ok(view.textContent.includes(P));
  assertInert(view, 'person');

  await go('#/systems', () => view.querySelector('.error'));
  assert.ok(view.textContent.includes(P));
  assertInert(view, 'error line');

  await go('#/consents?purpose=' + encodeURIComponent(P), () =>
    view.querySelector('table')
  );
  assertInert(view, 'consents');

  await go('#/person/' + encodeURIComponent(P), () =>
    view.querySelector('input[name=id]')
  );
  assertInert(view, 'person lookup form');
  assert.equal(view.querySelector('input[name=id]').value, P);

  await go('#/config', () => view.querySelector('h2'));
  assertInert(view, 'config');
});
