// Every template in the three screens, fed hostile strings in every field the server or the page can
// supply. The check is on the parsed DOM, not on the HTML text: no element or attribute the markup did
// not intend may exist, whatever the payload tried.
import assert from 'node:assert/strict';
import { test } from 'node:test';

import { JSDOM } from 'jsdom';

const dom = new JSDOM('<!doctype html><body></body>', {
  url: 'https://app.example/',
});
const { window } = dom;
Object.assign(globalThis, {
  window,
  document: window.document,
  HTMLElement: window.HTMLElement,
  customElements: window.customElements,
  CustomEvent: window.CustomEvent,
  localStorage: window.localStorage,
  location: window.location,
  CSS: { escape: s => String(s).replace(/[^\w-]/g, c => `\\${c}`) },
});

const P = `"'><svg/onload=alert(1)>`;
const HASH = `sha256:${'ab'.repeat(32)}`;
const json = (body, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });

const NOTICE = {
  id: P,
  version: 5,
  language: 'en',
  hash: HASH,
  text: `# ${P}\n\n${P} [x](javascript:alert(1)) [y](https://a.example/${P})\n\n- ${P}\n\n{{child_name}}`,
  languages: ['en', P],
  display_placeholders: ['child_name'],
  links: {
    withdraw: 'javascript:alert(1)',
    rights: `https://r.example/${P}`,
    privacy_policy: P,
  },
  purposes: [
    {
      id: P,
      label: P,
      description: P,
      data_items: [P, P],
      mandatory: true,
      legal_basis: 'consent',
    },
    {
      id: 'opt',
      label: P,
      description: P,
      data_items: [P],
      mandatory: false,
      legal_basis: 'consent',
    },
  ],
};
const ARTEFACT = {
  principal: P,
  child_or_ward: false,
  purposes: {
    [P]: {
      label: P,
      state: P,
      valid: true,
      basis: 'consent',
      legal_basis: P,
      clause: P,
      since: P,
      expires: P,
      continues_after_withdrawal: P,
    },
    plain: {
      label: P,
      state: 'active',
      valid: true,
      basis: 'consent',
      legal_basis: 'consent',
      since: '2026-10-08T10:00:00Z',
    },
    legit: {
      label: P,
      state: 'active',
      valid: true,
      basis: 'legitimate_use',
      legal_basis: 'legitimate_use',
      clause: P,
    },
  },
};
const PROBLEM = {
  type: 'urn:lattiq:consent:problem:capture_refused',
  title: P,
  detail: P,
  errors: [
    { code: 'child_barred', purpose: P },
    { code: 'reask_too_soon', purpose: P, reask_after: P },
    { code: P, purpose: P },
  ],
};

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

/** Fails on any element or attribute that a payload could have created. */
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
      assert.ok(
        !/[<>]/.test(name),
        `${where}: attribute name broken out of its tag`
      );
    }
  }
}

async function until(check, what) {
  for (let i = 0; i < 100; i++) {
    const value = check();
    if (value) return value;
    await new Promise(r => setTimeout(r, 5));
  }
  throw new Error(`timed out waiting for ${what}`);
}

function mount(tag, attrs) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  document.body.append(el);
  return el;
}

function stubFetch(routes) {
  globalThis.fetch = async (url, init) => {
    const path = new URL(url, 'https://app.example/').pathname;
    const handler = routes[path];
    if (!handler) return json({}, 404);
    return handler(init);
  };
}

await import('../consent-notice.js');
await import('../consent-banner.js');
await import('../consent-manage.js');

test('consent-notice: hostile notice, attributes and strings stay inert', async () => {
  stubFetch({
    '/notice': () => json(NOTICE),
    '/capture': () => json(PROBLEM, 422),
  });
  const el = mount('consent-notice', {
    'notice-url': '/notice',
    'capture-url': '/capture',
    principal: P,
    channel: P,
    'child-name': P,
    lang: 'en',
    strings: JSON.stringify({ save: P, mandatory: P, optional: P, data: P }),
  });
  const root = await until(
    () => el.shadowRoot.querySelector('form fieldset'),
    'the notice'
  ).then(() => el.shadowRoot);
  assert.ok(root.textContent.includes(P), 'the payload is shown as text');
  assertInert(root, 'notice');

  for (const radio of root.querySelectorAll('input[value=accept]')) {
    radio.checked = true;
    radio.dispatchEvent(new window.Event('change', { bubbles: true }));
  }
  root
    .querySelector('form')
    .dispatchEvent(new window.Event('submit', { bubbles: true }));
  await until(() => root.querySelector('#err p'), 'the refusal text');
  assert.ok(root.querySelector('#err').textContent.includes(P));
  assertInert(root, 'notice refusal');
  el.remove();
});

test('consent-notice: the confirmation after a capture stays inert', async () => {
  stubFetch({
    '/notice': () => json(NOTICE),
    '/capture': () =>
      json({
        events: [],
        artefact: {
          purposes: {
            [P]: {
              state: P,
              expires: P,
              until: P,
              continues_after_withdrawal: P,
            },
          },
        },
      }),
  });
  const el = mount('consent-notice', {
    'notice-url': '/notice',
    'capture-url': '/capture',
    principal: 'p1',
    'child-name': P,
  });
  const root = await until(
    () => el.shadowRoot.querySelector('form fieldset'),
    'the notice'
  ).then(() => el.shadowRoot);
  for (const radio of root.querySelectorAll('input[value=accept]')) {
    radio.checked = true;
    radio.dispatchEvent(new window.Event('change', { bubbles: true }));
  }
  root
    .querySelector('form')
    .dispatchEvent(new window.Event('submit', { bubbles: true }));
  await until(() => root.querySelector('#done'), 'the confirmation');
  assertInert(root, 'notice confirmation');
  el.remove();
});

test('consent-notice: a missing placeholder and an unreachable service stay inert', async () => {
  stubFetch({ '/notice': () => json(NOTICE) });
  const missing = mount('consent-notice', {
    'notice-url': '/notice',
    'capture-url': '/capture',
    principal: P,
    strings: JSON.stringify({ placeholder: P, down: P }),
  });
  await until(() => missing.shadowRoot.querySelector('.err'), 'the error');
  assert.ok(missing.shadowRoot.textContent.includes(P));
  assertInert(missing.shadowRoot, 'placeholder error');
  missing.remove();

  stubFetch({});
  const down = mount('consent-notice', {
    'notice-url': '/gone',
    'capture-url': '/capture',
    principal: P,
    strings: JSON.stringify({ down: P }),
  });
  await until(() => down.shadowRoot.querySelector('.err'), 'the error');
  assert.ok(down.shadowRoot.textContent.includes(P));
  assertInert(down.shadowRoot, 'down error');
  down.remove();
});

test('consent-banner: first layer, second layer and reopen button stay inert', async () => {
  stubFetch({ '/notice': () => json(NOTICE) });
  const el = mount('consent-banner', {
    'notice-url': '/notice',
    'capture-url': '/capture',
    purposes: `${P},opt`,
    principal: P,
    channel: P,
    lang: 'en',
    actor: P,
    strings: JSON.stringify({
      summary: P,
      acceptAll: P,
      rejectAll: P,
      choose: P,
      settings: P,
      close: P,
    }),
  });
  const root = el.shadowRoot;
  await until(() => root.querySelector('[data-act=choose]'), 'first layer');
  assert.ok(root.textContent.includes(P));
  assertInert(root, 'banner first layer');

  root.querySelector('[data-act=choose]').click();
  await until(() => root.querySelector('consent-notice'), 'second layer');
  assertInert(root, 'banner second layer');
  assertInert(
    root.querySelector('consent-notice').shadowRoot ?? root,
    'banner notice'
  );
  el.remove();
});

test('consent-banner: a refused accept-all shows the problem as inert text', async () => {
  localStorage.clear();
  stubFetch({
    '/notice': () => json(NOTICE),
    '/capture': () => json(PROBLEM, 422),
  });
  const el = mount('consent-banner', {
    'notice-url': '/notice',
    'capture-url': '/capture',
    purposes: 'opt',
  });
  const root = el.shadowRoot;
  await until(() => root.querySelector('[data-act=acceptAll]'), 'first layer');
  root.querySelector('[data-act=acceptAll]').click();
  await until(() => root.querySelector('.err p'), 'the refusal');
  assert.ok(root.textContent.includes(P));
  assertInert(root, 'banner refusal');
  el.remove();
});

test('consent-manage: rows, confirmation, refusal and load failure stay inert', async () => {
  stubFetch({
    '/notice': () => json(NOTICE),
    '/state/p1': () => json(ARTEFACT),
    '/capture': () => json(PROBLEM, 422),
  });
  const el = mount('consent-manage', {
    'notice-url': '/notice',
    'state-url': '/state/{principal}',
    'capture-url': '/capture',
    principal: 'p1',
    'recorded-by': P,
    strings: JSON.stringify({ title: P, withdraw: P, empty: P }),
  });
  const root = el.shadowRoot;
  await until(() => root.querySelector('[data-act=ask]'), 'the rows');
  assert.ok(root.textContent.includes(P));
  assertInert(root, 'manage rows');

  root.querySelector('[data-act=ask]').click();
  await until(() => root.querySelector('[data-act=confirm]'), 'confirm step');
  assertInert(root, 'manage confirm step');

  root.querySelector('[data-act=confirm]').click();
  await until(() => root.querySelector('#msg .err'), 'the refusal');
  assertInert(root, 'manage refusal');
  el.remove();

  stubFetch({});
  const failing = mount('consent-manage', {
    'state-url': '/state/{principal}',
    principal: P,
    strings: JSON.stringify({ retry: P }),
  });
  await until(
    () => failing.shadowRoot.querySelector('[data-act=reload]'),
    'the error'
  );
  assertInert(failing.shadowRoot, 'manage load failure');
  failing.remove();
});
