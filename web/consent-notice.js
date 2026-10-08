// <consent-notice>: shows a consent notice, collects one accept or decline per purpose,
// and sends the capture through the fiduciary's proxy. No dependencies, no build step.
// Pure helpers are exported so they can be tested and reused by consent-banner.js and consent-manage.js.

export const LANGUAGES = [
  'en',
  'as',
  'bn',
  'brx',
  'doi',
  'gu',
  'hi',
  'kn',
  'ks',
  'kok',
  'mai',
  'ml',
  'mni',
  'mr',
  'ne',
  'or',
  'pa',
  'sa',
  'sat',
  'sd',
  'ta',
  'te',
  'ur',
];
const RTL = new Set(['ur', 'ks', 'sd']);
export const isRtl = lang => RTL.has(String(lang).toLowerCase().split('-')[0]);

/** @type {Record<string, any>} */
export const STRINGS = {
  language: 'Language',
  mandatory: 'Needed for the service',
  optional: 'Optional',
  data: 'Data used',
  accept: 'Accept',
  decline: 'Decline',
  save: 'Save my choices',
  saving: 'Saving...',
  loading: 'Loading the notice...',
  unanswered: 'Please choose Accept or Decline for every purpose.',
  unavailable: 'This notice is not available in that language.',
  placeholder:
    'This notice needs a value that this page did not supply, so it cannot be shown.',
  done: 'Your choices are saved',
  withdraw: 'How to withdraw',
  rights: 'Your rights',
  complain: 'Complain to the Data Protection Board',
  policy: 'Privacy policy',
  until: d => `until ${d}`,
  because: r => `Continues because: ${r}`,
  state: {
    active: 'Accepted',
    declined: 'Declined',
    withdrawn: 'Withdrawn',
    expired: 'Expired',
    superseded: 'Accepted, to be asked again',
    never_asked: 'Not asked',
  },
  refusal: {
    guardian_required:
      'A parent or guardian needs to give consent for this account. Please ask them to do it, or contact us and we will help.',
    child_barred: p =>
      `"${p}" cannot be used with a child's data, so it cannot be switched on.`,
    notice_not_current:
      'This notice was updated after it was loaded. Please read the new version and choose again.',
    reask_too_soon: (p, d) =>
      `You said no to "${p}" recently. We will not ask again until ${d}.`,
    preselection_not_allowed:
      'A choice was filled in before you made it, which is not allowed here. Please choose again yourself.',
    purpose_retired: p => `"${p}" is no longer offered.`,
  },
  problem: {
    in_progress:
      'Your last request is still being saved. Please wait a moment and try again.',
    notice_hash_mismatch:
      'The notice changed while you were reading it. Please reload and read the latest version.',
    notice_unknown: 'This notice could not be found. Nothing was saved.',
    notice_purpose_mismatch:
      'The choices do not match the notice shown. Nothing was saved.',
    purpose_unknown:
      'One of the purposes is not recognised. Nothing was saved.',
  },
  denied: 'You are not allowed to do this. Please sign in again.',
  down: 'The service is not available right now. Nothing was saved. Please try again later.',
  generic: 'Something went wrong and nothing was saved. Please try again.',
};

// The only place the screens write markup into a shadow root. Callers pass strings in which every
// dynamic value went through escapeHtml(). One sink lets ESLint (no-unsanitized) flag any other use.
export function setHtml(node, html) {
  // eslint-disable-next-line no-unsanitized/property -- html is built with escapeHtml()
  node.innerHTML = html;
}

export const escapeHtml = s =>
  String(s).replace(
    /[&<>"']/g,
    c =>
      ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[
        c
      ]
  );

// Markdown subset: #-headings (demoted one level), **bold**, *italic*, [text](http-url), bare http(s) URLs,
// - / 1. lists, paragraphs. Every character of input is escaped; nothing else becomes markup.
const INLINE =
  /\[([^\]]+)\]\((https?:\/\/[^\s)<>]+)\)|(https?:\/\/[^\s<>]+)|\*\*(.+?)\*\*|\*(\S(?:.*?\S)?)\*/g;
const SAFE_SCHEMES = new Set(['http:', 'https:', 'mailto:']);
// A fiduciary-supplied URL is used as an href only with one of these schemes; relative URLs pass.
export function safeUrl(raw) {
  if (typeof raw !== 'string' || !raw) return null;
  try {
    return SAFE_SCHEMES.has(new URL(raw, 'https://base.invalid/').protocol)
      ? raw
      : null;
  } catch {
    return null;
  }
}
const link = (url, text) =>
  `<a href="${escapeHtml(url)}" rel="noopener noreferrer">${text}</a>`;
function inline(raw) {
  let out = '',
    last = 0;
  for (const m of raw.matchAll(INLINE)) {
    out += escapeHtml(raw.slice(last, m.index));
    last = m.index + m[0].length;
    if (m[2]) out += link(m[2], inline(m[1]));
    else if (m[3]) {
      const url = m[3].replace(/[.,;:!?)]+$/, '');
      out += link(url, escapeHtml(url)) + escapeHtml(m[3].slice(url.length));
    } else if (m[4]) out += `<strong>${inline(m[4])}</strong>`;
    else out += `<em>${inline(m[5])}</em>`;
  }
  return out + escapeHtml(raw.slice(last));
}

export function renderMarkdown(src) {
  const html = [];
  let para = [],
    list = null;
  const flushPara = () => {
    if (para.length) html.push(`<p>${inline(para.join(' '))}</p>`);
    para = [];
  };
  const flushList = () => {
    if (list)
      html.push(
        `<${list.tag}>${list.items.map(i => `<li>${inline(i)}</li>`).join('')}</${list.tag}>`
      );
    list = null;
  };
  for (const line of String(src).replace(/\r\n?/g, '\n').split('\n')) {
    let m;
    if (!line.trim()) {
      flushPara();
      flushList();
    } else if ((m = line.match(/^(#{1,6})\s+(.*?)\s*#*\s*$/))) {
      flushPara();
      flushList();
      const level = Math.min(m[1].length + 1, 6);
      html.push(`<h${level}>${inline(m[2])}</h${level}>`);
    } else if ((m = line.match(/^\s*(?:([-*])|(\d+[.)]))\s+(.*)$/))) {
      flushPara();
      const tag = m[1] ? 'ul' : 'ol';
      if (list && list.tag !== tag) flushList();
      (list ??= { tag, items: [] }).items.push(m[3]);
    } else {
      flushList();
      para.push(line.trim());
    }
  }
  flushPara();
  flushList();
  return html.join('\n');
}

// Display-time placeholders stay verbatim in the hashed text; the screen fills them after rendering.
export const placeholderAttr = name => name.replace(/_/g, '-');
export const missingPlaceholders = (names, values) =>
  names.filter(n => !values[n]);
export function fillPlaceholders(html, values) {
  return html.replace(
    /\{\{(child_name|original_consent_date)\}\}/g,
    (all, n) => (values[n] ? escapeHtml(values[n]) : all)
  );
}

export function languageOptions(codes = LANGUAGES, uiLang = 'en') {
  let names = null;
  try {
    names = new Intl.DisplayNames([uiLang], { type: 'language' });
  } catch {
    /* codes are shown instead */
  }
  return codes.map(code => {
    let own = code;
    try {
      own =
        new Intl.DisplayNames([code], { type: 'language' }).of(code) ?? code;
    } catch {
      /* keep code */
    }
    let name = own;
    if (own === code && names) {
      try {
        name = names.of(code) ?? code;
      } catch {
        /* a malformed code is shown as it is */
      }
    }
    return { code, name };
  });
}

// The exact POST /v1/captures body. The notice reference is passed through as fetched; nothing is recomputed.
/**
 * @param {{ principal: string, actor?: object, recordedBy?: string, childOrWard?: boolean, channel: string,
 *   method?: string, notice?: any, choices: { purpose: string, choice: string, preselected?: boolean }[], custom?: object }} request
 */
export function buildCapture({
  principal,
  actor = { type: 'principal' },
  recordedBy,
  childOrWard,
  channel,
  method = 'screen',
  notice,
  choices,
  custom,
}) {
  const body = { principal };
  if (typeof childOrWard === 'boolean') body.child_or_ward = childOrWard;
  body.actor = actor;
  if (recordedBy) body.recorded_by = { subject: recordedBy };
  body.channel = channel;
  body.method = method;
  if (notice) {
    body.notice = {
      id: notice.id,
      version: notice.version,
      language: notice.language,
      hash: notice.hash,
    };
    if (notice.privacy_policy_hash)
      body.notice.privacy_policy_hash = notice.privacy_policy_hash;
  }
  body.choices = choices.map(c => ({
    purpose: c.purpose,
    choice: c.choice,
    preselected: c.preselected === true,
  }));
  if (custom) body.custom = custom;
  return body;
}

// Turns a problem+json response into plain sentences. `labels` maps purpose ids to names the person has seen.
export function describeProblem(
  status,
  problem,
  { labels = {}, lang = 'en', strings = STRINGS } = {}
) {
  const slug = String(problem?.type ?? '')
    .split(':')
    .pop();
  const name = id => labels[id] ?? id;
  const date = iso => formatDate(iso, lang);
  if (slug === 'capture_refused' && Array.isArray(problem.errors)) {
    const out = problem.errors.map(e => {
      const msg = strings.refusal[e.code];
      return typeof msg === 'function'
        ? msg(name(e.purpose), e.reask_after && date(e.reask_after))
        : (msg ?? strings.generic);
    });
    return [...new Set(out)];
  }
  if (strings.problem[slug]) return [strings.problem[slug]];
  if (status === 401 || status === 403) return [strings.denied];
  if (status === 0 || status >= 500) return [strings.down];
  return [strings.generic];
}

export function formatDate(iso, lang = 'en') {
  try {
    return new Intl.DateTimeFormat(lang, { dateStyle: 'long' }).format(
      new Date(iso)
    );
  } catch {
    return iso;
  }
}

export const refusalCodes = problem => (problem?.errors ?? []).map(e => e.code);

export async function fetchNotice(url, lang, fetchFn = globalThis.fetch) {
  const u = new URL(url, globalThis.location?.href ?? 'http://localhost');
  u.searchParams.set('lang', lang);
  const res = await fetchFn(u.toString(), {
    headers: { accept: 'application/json' },
  });
  if (!res.ok)
    throw Object.assign(new Error(`notice ${res.status}`), {
      status: res.status,
    });
  return res.json();
}

/**
 * @param {string} url
 * @param {object} body
 * @param {{ key?: string, fetchFn?: typeof fetch }} options
 */
export async function postCapture(
  url,
  body,
  { key, fetchFn = globalThis.fetch } = {}
) {
  let res;
  try {
    res = await fetchFn(url, {
      method: 'POST',
      headers: { 'content-type': 'application/json', 'idempotency-key': key },
      body: JSON.stringify(body),
    });
  } catch {
    return { ok: false, status: 0, problem: null };
  }
  const data = await res.json().catch(() => null);
  return res.ok
    ? { ok: true, status: res.status, data }
    : { ok: false, status: res.status, problem: data };
}

// One key per distinct body, so a retry after a dropped response replays instead of writing twice.
export function keyer() {
  let last = null;
  return body => {
    const sig = JSON.stringify(body);
    if (last?.sig !== sig) last = { sig, key: globalThis.crypto.randomUUID() };
    return last.key;
  };
}

// The purposes the screen collects a choice for: consent purposes only, narrowed by the `purposes` attribute when given.
// A legitimate-use purpose takes no consent, so the server would refuse a choice for it.
export const consentPurposes = (purposes, only) =>
  purposes.filter(
    p => p.legal_basis !== 'legitimate_use' && (!only || only.includes(p.id))
  );

// The `languages` attribute overrides the languages the notice response lists.
export const noticeLanguages = (notice, override) =>
  override
    ? override.split(',').map(s => s.trim())
    : (notice.languages ?? LANGUAGES);

// Nothing is selected unless the fetched policy allows pre-selecting optional purposes. Mandatory purposes are never pre-selected.
export function initialChoices(notice, purposes) {
  const choices = new Map();
  if (notice.policy?.preselect_optional === true)
    for (const p of purposes.filter(x => !x.mandatory))
      choices.set(p.id, { choice: 'accept', preselected: true });
  return choices;
}

// Accept and decline are built by one function, so size, weight, order and styling cannot differ.
export function purposeHtml(p, selected, t) {
  const radio = (value, label) =>
    `<label class="opt"><input type="radio" name="${escapeHtml(p.id)}" value="${value}"${selected === value ? ' checked' : ''}><span>${escapeHtml(label)}</span></label>`;
  return `<fieldset data-purpose="${escapeHtml(p.id)}"><legend>${escapeHtml(p.label)}</legend><p>${escapeHtml(p.description)}</p>
    <p class="muted">${escapeHtml(t.data)}: ${p.data_items.map(escapeHtml).join(', ')}</p>
    <div class="opts">${radio('accept', t.accept)}${radio('decline', t.decline)}</div></fieldset>`;
}

export const BASE_CSS = `
:host{display:block;font:var(--consent-font,16px/1.5 system-ui,sans-serif);color:var(--consent-fg,#1b1f24);
 --_bg:var(--consent-bg,#fff);--_muted:var(--consent-muted,#586069);--_border:var(--consent-border,#c5ccd3);
 --_accent:var(--consent-accent,#0b5cad);--_accent-fg:var(--consent-accent-fg,#fff);--_err:var(--consent-error,#a4161a);--_r:var(--consent-radius,8px)}
@media (prefers-color-scheme:dark){:host{color:var(--consent-fg,#e6e9ec);--_bg:var(--consent-bg,#14181d);--_muted:var(--consent-muted,#9aa5b1);
 --_border:var(--consent-border,#3a434d);--_accent:var(--consent-accent,#6cb2f5);--_accent-fg:var(--consent-accent-fg,#06192b);--_err:var(--consent-error,#ff8a8d)}}
*{box-sizing:border-box}.card{background:var(--_bg);border:1px solid var(--_border);border-radius:var(--_r);padding:1rem;max-width:42rem}
h2,h3,h4{line-height:1.3}a{color:var(--_accent)}fieldset{border:1px solid var(--_border);border-radius:var(--_r);margin:0 0 1rem;padding:.75rem 1rem}
legend{font-weight:600;padding:0 .25rem}.muted{color:var(--_muted);margin:.25rem 0}.row{display:flex;gap:.75rem;flex-wrap:wrap;align-items:center}
.opts{display:grid;grid-template-columns:1fr 1fr;gap:.75rem;margin-top:.5rem}
.opt,button{min-height:2.75rem;font:inherit;border:2px solid var(--_accent);border-radius:var(--_r);background:transparent;color:inherit;padding:.5rem 1rem;
 display:flex;align-items:center;justify-content:center;cursor:pointer;position:relative;text-align:center}
.opt input{position:absolute;opacity:0;inset:0;cursor:pointer;margin:0}.opt:has(:checked){background:var(--_accent);color:var(--_accent-fg)}
.opt:focus-within,button:focus-visible,select:focus-visible{outline:3px solid var(--_accent);outline-offset:2px}
button.primary{background:var(--_accent);color:var(--_accent-fg)}button[disabled]{opacity:.6;cursor:progress}
select{font:inherit;min-height:2.5rem;background:var(--_bg);color:inherit;border:1px solid var(--_border);border-radius:var(--_r);padding:0 .5rem}
.err{color:var(--_err);margin:.5rem 0}.err p{margin:.25rem 0}[dir=rtl]{text-align:right}.text{margin-bottom:1rem}`;

const el = v => escapeHtml(v ?? '');

// Outside a browser (the tests import the helpers in Node) there is no HTMLElement; a stub keeps the import working.
export const ElementBase = /** @type {typeof HTMLElement} */ (
  globalThis.HTMLElement ?? class {}
);

class ConsentNotice extends ElementBase {
  static observedAttributes = ['lang'];
  #notice = null;
  #choices = new Map();
  #lang = 'en';
  #done = false;
  #busy = false;
  #key = keyer();
  #strings = STRINGS;
  #root = null;

  connectedCallback() {
    this.#root ??= this.attachShadow({ mode: 'open' });
    this.#root.addEventListener('change', e => this.#onChange(e));
    this.#root.addEventListener('submit', e => {
      e.preventDefault();
      this.#submit();
    });
    try {
      this.#strings = {
        ...STRINGS,
        ...JSON.parse(this.getAttribute('strings') ?? '{}'),
      };
    } catch {
      /* keep defaults */
    }
    this.#load(this.getAttribute('lang') || 'en');
  }
  attributeChangedCallback(name, old, value) {
    if (this.isConnected && old !== null && value && value !== this.#lang)
      this.#load(value);
  }

  get #t() {
    return this.#strings;
  }
  #attr(name, fallback = '') {
    return this.getAttribute(name) || fallback;
  }
  #json(name, fallback) {
    try {
      return JSON.parse(this.getAttribute(name)) ?? fallback;
    } catch {
      return fallback;
    }
  }
  #purposes() {
    const only =
      this.#attr('purposes') &&
      this.#attr('purposes')
        .split(',')
        .map(s => s.trim());
    return consentPurposes(this.#notice.purposes, only);
  }
  #labels() {
    return Object.fromEntries(
      (this.#notice?.purposes ?? []).map(p => [p.id, p.label])
    );
  }
  #emit(name, detail) {
    this.dispatchEvent(
      new CustomEvent(name, { detail, bubbles: true, composed: true })
    );
  }

  async #load(lang) {
    const previous = this.#lang;
    this.#lang = lang;
    this.#done = false;
    if (!this.#notice)
      this.#paint(`<p class="muted" role="status">${el(this.#t.loading)}</p>`);
    try {
      const notice = await fetchNotice(this.getAttribute('notice-url'), lang);
      const values = Object.fromEntries(
        notice.display_placeholders.map(n => [
          n,
          this.#attr(placeholderAttr(n)),
        ])
      );
      const missing = missingPlaceholders(notice.display_placeholders, values);
      if (missing.length) {
        this.#emit('consent-error', { kind: 'placeholder', missing });
        return this.#paint(
          `<p class="err" role="alert">${el(this.#t.placeholder)}</p>`
        );
      }
      this.#notice = notice;
      this.#lang = notice.language;
      if (!this.#choices.size)
        this.#choices = initialChoices(notice, this.#purposes());
      this.#render(values);
    } catch (e) {
      this.#lang = previous;
      this.#emit('consent-error', { kind: 'notice', status: e.status ?? 0 });
      if (this.#notice) {
        this.#render();
        this.#flash([this.#t.unavailable]);
      } else this.#paint(`<p class="err" role="alert">${el(this.#t.down)}</p>`);
    }
  }

  #paint(inner) {
    setHtml(
      this.#root,
      `<style>${BASE_CSS}</style><section class="card">${inner}</section>`
    );
  }
  #flash(messages) {
    const box = this.#root.querySelector('#err');
    setHtml(box, messages.map(m => `<p>${el(m)}</p>`).join(''));
    box.hidden = !messages.length;
  }

  #render(values = this.#values ?? {}) {
    this.#values = values;
    const n = this.#notice,
      t = this.#t,
      dir = isRtl(n.language) ? 'rtl' : 'ltr';
    const group = mandatory => {
      const items = this.#purposes().filter(p => p.mandatory === mandatory);
      return !items.length
        ? ''
        : `<fieldset><legend>${el(mandatory ? t.mandatory : t.optional)}</legend>${items.map(p => purposeHtml(p, this.#choices.get(p.id)?.choice, t)).join('')}</fieldset>`;
    };
    const links = [
      ['withdraw', t.withdraw],
      ['rights', t.rights],
      ['complain_to_board', t.complain],
      ['privacy_policy', t.policy],
    ]
      .filter(([k]) => safeUrl(n.links?.[k]))
      .map(([k, label]) => `<li>${link(n.links[k], el(label))}</li>`)
      .join('');
    const langs = noticeLanguages(n, this.#attr('languages'));
    this.#paint(`<div dir="${dir}" lang="${el(n.language)}">
      <div class="row"><label for="lang">${el(t.language)}</label><select id="lang">${languageOptions(
        langs,
        n.language
      )
        .map(
          o =>
            `<option value="${el(o.code)}"${o.code === n.language ? ' selected' : ''} lang="${el(o.code)}">${el(o.name)}</option>`
        )
        .join('')}</select></div>
      <div class="text">${fillPlaceholders(renderMarkdown(n.text), values)}</div>
      <div id="err" class="err" role="alert" hidden></div>
      <form novalidate>${this.#done ? '' : group(true) + group(false) + `<button type="submit" class="primary" id="save">${el(t.save)}</button>`}</form>
      <ul class="links">${links}</ul></div>`);
  }
  #values = null;

  #onChange(e) {
    if (e.target.id === 'lang') return this.#load(e.target.value);
    if (e.target.type !== 'radio') return;
    const prior = this.#choices.get(e.target.name);
    this.#choices.set(e.target.name, {
      choice: e.target.value,
      preselected:
        prior?.preselected === true && prior.choice === e.target.value,
    });
  }

  async #submit() {
    if (this.#busy || !this.#notice) return;
    const wanted = this.#purposes();
    const open = wanted.find(p => !this.#choices.has(p.id));
    if (open) {
      this.#flash([this.#t.unanswered]);
      return this.#root
        .querySelector(`[name="${CSS.escape(open.id)}"]`)
        ?.focus();
    }
    const body = buildCapture({
      principal: this.#attr('principal'),
      actor: this.#json('actor', { type: 'principal' }),
      recordedBy: this.#attr('recorded-by'),
      childOrWard: this.hasAttribute('child-or-ward')
        ? this.getAttribute('child-or-ward') !== 'false'
        : undefined,
      channel: this.#attr('channel', 'web'),
      method: this.#attr('method', 'screen'),
      notice: this.#notice,
      choices: wanted.map(p => ({ purpose: p.id, ...this.#choices.get(p.id) })),
      custom: this.#json('custom', undefined),
    });
    this.#busy = true;
    const save = this.#root.querySelector('#save');
    save.disabled = true;
    save.textContent = this.#t.saving;
    const res = await postCapture(this.getAttribute('capture-url'), body, {
      key: this.#key(body),
    });
    this.#busy = false;
    if (res.ok) return this.#confirm(res.data, body);
    const codes = refusalCodes(res.problem);
    const messages = describeProblem(res.status, res.problem, {
      labels: this.#labels(),
      lang: this.#lang,
      strings: this.#t,
    });
    this.#emit('consent-error', {
      kind: 'capture',
      status: res.status,
      problem: res.problem,
      messages,
      request: body,
    });
    const stale =
      codes.includes('notice_not_current') ||
      codes.includes('preselection_not_allowed') ||
      res.problem?.type?.endsWith('notice_hash_mismatch');
    if (stale) this.#choices.clear();
    if (stale) await this.#load(this.#lang);
    else this.#render();
    this.#flash(messages);
    this.#root.querySelector('#err').scrollIntoView?.({ block: 'nearest' });
  }

  #confirm(data, request) {
    const t = this.#t,
      n = this.#notice;
    const rows = request.choices
      .map(c => {
        const ap = data.artefact?.purposes?.[c.purpose] ?? {};
        const until = ap.expires || ap.until;
        const extra = [
          until && c.choice === 'accept'
            ? t.until(formatDate(until, this.#lang))
            : '',
          ap.continues_after_withdrawal
            ? t.because(ap.continues_after_withdrawal)
            : '',
        ]
          .filter(Boolean)
          .join('. ');
        return `<li><strong>${el(this.#labels()[c.purpose] ?? c.purpose)}</strong>: ${el(t.state[ap.state] ?? t.state[c.choice === 'accept' ? 'active' : 'declined'])}${extra ? ` (${el(extra)})` : ''}</li>`;
      })
      .join('');
    this.#done = true;
    this.#render();
    setHtml(
      this.#root.querySelector('form'),
      `<div role="status"><h3 tabindex="-1" id="done">${el(t.done)}</h3><ul>${rows}</ul></div>`
    );
    this.#root.querySelector('#done').focus();
    this.#emit('consent-captured', {
      request,
      response: data,
      notice: {
        id: n.id,
        version: n.version,
        language: n.language,
        hash: n.hash,
      },
    });
  }
}

if (
  globalThis.customElements &&
  !globalThis.customElements.get('consent-notice')
)
  globalThis.customElements.define('consent-notice', ConsentNotice);
