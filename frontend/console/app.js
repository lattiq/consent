// Router and screen controllers. Hash routes: #/overview, #/systems, #/consents, #/person/<id>, #/config[/<version>].

import { ApiError, createClient, tokenStore } from './api.js';
import { loadConfig } from './config.js';
import {
  closestOf,
  formOf,
  inputById,
  insertHtml,
  setHtml,
  targetOf,
} from './dom.js';
import { esc } from './format.js';
import {
  goNext,
  goPrev,
  currentCursor,
  hasNext,
  hasPrev,
  newPager,
  pageNumber,
  withNext,
} from './pagination.js';
import * as v from './views.js';

const store = tokenStore(globalThis.sessionStorage);
const settings = await loadConfig(globalThis.fetch.bind(globalThis));
// Each navigation cancels the requests of the screen it leaves.
let navigation = new AbortController();
const client = createClient({
  base:
    settings.apiBase ||
    /** @type {HTMLMetaElement | null} */ (
      document.querySelector('meta[name="api-base"]')
    )?.content ||
    '/v1',
  token: store.get,
  signal: () => navigation.signal,
});
const view = document.getElementById('view');
const status = document.getElementById('status');
let generation = 0;

const routes = { overview, systems, consents, person, config };

function parseHash() {
  const [path, query = ''] = location.hash.replace(/^#\/?/, '').split('?');
  const [name = 'overview', ...rest] = path.split('/');
  return {
    name: routes[name] ? name : 'overview',
    arg: rest.length ? decodeURIComponent(rest.join('/')) : '',
    params: new URLSearchParams(query),
  };
}

async function render() {
  const mine = ++generation;
  navigation.abort();
  navigation = new AbortController();
  const { name, arg, params } = parseHash();
  document
    .querySelectorAll('nav.main a')
    .forEach(a =>
      a.toggleAttribute('aria-current', a.getAttribute('href') === `#/${name}`)
    );
  view.onclick = view.onsubmit = null;
  view.setAttribute('aria-busy', 'true');
  status.textContent = 'Loading';
  try {
    await routes[name](arg, params, () => mine === generation);
    status.textContent = '';
  } catch (err) {
    if (mine !== generation) return;
    setHtml(view, errorHtml(err));
    status.textContent = '';
  } finally {
    if (mine === generation) view.removeAttribute('aria-busy');
    paintToken();
  }
}

function errorHtml(err) {
  if (!(err instanceof ApiError))
    return `<p class="error" role="alert">${esc(err.message)}</p>`;
  const hint =
    err.status === 401
      ? ' Paste a valid staff token above, or check the proxy that injects it.'
      : err.status === 403
        ? ' This token lacks the staff role for this screen.'
        : '';
  return `<p class="error" role="alert">${esc(err.message)}${esc(hint)}</p>`;
}

async function overview(_arg, _params, live) {
  const { data } = await client.stats();
  if (live()) setHtml(view, v.overviewHtml(data));
}

async function systems(_arg, _params, live) {
  const { data } = await client.systems();
  if (live()) setHtml(view, v.systemsHtml(data));
}

async function consents(_arg, params, live) {
  const filters = {
    purpose: params.get('purpose') ?? '',
    state: params.get('state') ?? '',
    notice_pending: params.get('notice_pending') === 'true',
    stale_notice: params.get('stale_notice') === 'true',
  };
  const { data: stats } = await client.stats();
  const purposes = Object.keys(stats.purposes);
  let pager = newPager();
  const draw = async () => {
    if (!filters.purpose) {
      setHtml(view, v.consentsHtml(null, filters, purposes, ''));
      return;
    }
    const { data } = await client.principals({
      purpose: filters.purpose,
      state: filters.state,
      cursor: currentCursor(pager),
      notice_pending: filters.notice_pending || undefined,
      stale_notice: filters.stale_notice || undefined,
    });
    if (!live()) return;
    pager = withNext(pager, data.next_cursor);
    setHtml(
      view,
      v.consentsHtml(
        data,
        filters,
        purposes,
        v.pagerHtml(hasPrev(pager), hasNext(pager), pageNumber(pager))
      )
    );
  };
  view.onclick = async e => {
    const dir = closestOf(e, '[data-page]')?.dataset.page;
    if (!dir) return;
    pager = dir === 'next' ? goNext(pager) : goPrev(pager);
    try {
      await draw();
    } catch (err) {
      setHtml(view, errorHtml(err));
    }
  };
  view.onsubmit = e => {
    e.preventDefault();
    const f = formOf(e);
    const q = new URLSearchParams();
    for (const k of ['purpose', 'state'])
      if (f.get(k)) q.set(k, String(f.get(k)));
    for (const k of ['notice_pending', 'stale_notice'])
      if (f.get(k)) q.set(k, 'true');
    location.hash = `#/consents?${q}`;
  };
  await draw();
}

function person(id, _params, live) {
  const form = `<form id="lookup" class="filters"><label>Principal id <input name="id" value="${esc(id)}" required autocomplete="off" spellcheck="false"></label><button type="submit">Open</button></form>`;
  view.onsubmit = e => {
    e.preventDefault();
    location.hash = `#/person/${encodeURIComponent(String(formOf(e).get('id')).trim())}`;
  };
  if (!id) {
    setHtml(view, `${form}<p class="empty">Enter a principal id.</p>`);
    return Promise.resolve();
  }
  return personDetail(id, form, live);
}

async function personDetail(id, form, live) {
  const [{ data: artefact }, events, checks] = await Promise.all([
    client.artefact(id),
    client.events(id, { limit: 50 }),
    client.checks(id, { limit: 50 }),
  ]);
  if (!live()) return;
  setHtml(
    view,
    `${form}<h2>Artefact</h2>${v.artefactHtml(artefact)}
<h2>Evidence</h2><p class="actions"><label class="check"><input type="checkbox" id="with-checks"> Include check log</label>
<button type="button" id="download">Download evidence export</button><button type="button" id="verify">Verify evidence</button>
<label class="file">Or verify a saved file <input type="file" id="verify-file" accept="application/json,.json"></label></p><div id="verify-out" aria-live="polite"></div>
<h2>Events</h2><div id="events">${v.eventsHtml(events.data.items)}</div>${more('events', events.data.next_cursor)}
<h2>Checks</h2><div id="checks">${v.checksHtml(checks.data.items)}</div>${more('checks', checks.data.next_cursor)}`
  );
  wirePerson(id);
}

const more = (kind, cursor) =>
  cursor
    ? `<p><button type="button" data-more="${kind}" data-cursor="${esc(cursor)}">Load more</button></p>`
    : '';

function wirePerson(id) {
  const out = document.getElementById('verify-out');
  let held = null;
  const fetchEvidence = async () => {
    const { text } = await client.evidence(
      id,
      inputById('with-checks').checked
    );
    held = text;
    return text;
  };
  const show = async fn => {
    out.textContent = 'Working';
    try {
      await fn();
    } catch (err) {
      setHtml(out, errorHtml(err));
    }
  };
  const verify = async text => {
    const { data } = await client.verify(text);
    setHtml(out, v.verifyHtml(data));
  };
  document.getElementById('download').onclick = () =>
    show(async () => {
      const text = await fetchEvidence();
      const url = URL.createObjectURL(
        new Blob([text], { type: 'application/json' })
      );
      const a = Object.assign(document.createElement('a'), {
        href: url,
        download: `evidence-${id.replace(/[^\w.-]/g, '_')}.json`,
      });
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      out.textContent = 'Evidence downloaded. Use Verify evidence to check it.';
    });
  document.getElementById('verify').onclick = () =>
    show(async () => verify(held ?? (await fetchEvidence())));
  document.getElementById('verify-file').onchange = e =>
    show(async () => {
      const file = /** @type {HTMLInputElement} */ (targetOf(e)).files[0];
      if (file) await verify(await file.text());
    });
  view.onclick = async e => {
    const btn = closestOf(e, '[data-more]');
    if (!btn) return;
    const kind = btn.dataset.more;
    try {
      const { data } = await client[kind](id, {
        limit: 50,
        cursor: btn.dataset.cursor,
      });
      const target = document.getElementById(kind);
      const html = (kind === 'events' ? v.eventsHtml : v.checksHtml)(
        data.items
      );
      insertHtml(target, 'beforeend', html);
      insertHtml(btn.parentElement, 'afterend', more(kind, data.next_cursor));
      btn.parentElement.remove();
    } catch (err) {
      insertHtml(btn, 'afterend', errorHtml(err));
    }
  };
}

async function config(arg, _params, live) {
  const { data: list } = await client.versions();
  const selected = arg ? Number(arg) : null;
  const detail = list.items.length
    ? await client.version(arg || 'current')
    : null;
  if (!live()) return;
  setHtml(
    view,
    `<h2>Published versions</h2>${v.versionsHtml(list, selected ?? detail?.data.version)}${detail ? v.versionHtml(detail.data) : ''}`
  );
}

function paintToken() {
  const note = document.getElementById('token-state');
  note.textContent = store.get()
    ? 'Token set for this tab.'
    : store.expired()
      ? 'The token has expired and was removed. Paste a new one.'
      : 'No token: requests go without one (proxy mode).';
}

function wireTokenBar() {
  const input = inputById('token');
  document.getElementById('token-form').onsubmit = e => {
    e.preventDefault();
    store.set(input.value.trim());
    input.value = '';
    render();
  };
  document.getElementById('token-clear').onclick = () => {
    store.clear();
    input.value = '';
    render();
  };
  paintToken();
}

wireTokenBar();
addEventListener('hashchange', render);
render();
