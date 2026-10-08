// <consent-banner>: a compact first layer over <consent-notice> for cookie purposes.
// Nothing optional runs until a choice is recorded. Gate scripts with consent.granted(purpose) or
// <script type="text/plain" data-consent="purpose">, which this file activates on grant.
import {
  BASE_CSS,
  ElementBase,
  STRINGS,
  buildCapture,
  describeProblem,
  escapeHtml,
  fetchNotice,
  keyer,
  postCapture,
  setHtml,
} from './consent-notice.js';

const listeners = new Set();
let granted = {};
export const consent = {
  granted: purpose => granted[purpose] === true,
  onChange: fn => {
    listeners.add(fn);
    return () => listeners.delete(fn);
  },
};
globalThis.consent = consent;

function setGranted(next) {
  granted = next;
  for (const s of document.querySelectorAll(
    'script[type="text/plain"][data-consent]'
  )) {
    const tag = /** @type {HTMLScriptElement} */ (s);
    if (!consent.granted(tag.dataset.consent) || tag.dataset.activated)
      continue;
    const live = document.createElement('script');
    for (const { name, value } of s.attributes)
      if (name !== 'type' && name !== 'data-consent')
        live.setAttribute(name, value);
    live.textContent = s.textContent;
    tag.dataset.activated = 'true';
    s.after(live);
  }
  for (const fn of listeners) fn({ ...granted });
}

/** @type {Record<string, string>} */
export const BANNER = {
  summary:
    'We use cookies and similar tools for the purposes listed in our notice. Nothing optional runs until you choose.',
  acceptAll: 'Accept all',
  rejectAll: 'Reject all',
  choose: 'Choose',
  settings: 'Cookie settings',
  close: 'Close',
};

// Accept all, Reject all and Choose share one markup and one style: no button is larger, coloured or placed to steer the choice.
export const firstLayerHtml = t =>
  `<p id="sum">${escapeHtml(t.summary)}</p><div class="three">${[
    'acceptAll',
    'rejectAll',
    'choose',
  ]
    .map(
      k => `<button type="button" data-act="${k}">${escapeHtml(t[k])}</button>`
    )
    .join('')}</div>`;

class ConsentBanner extends ElementBase {
  #root;
  #store;
  /** @type {Record<string, any>} */ #strings = { ...STRINGS, ...BANNER };
  #key = keyer();
  #principal;

  connectedCallback() {
    this.#root = this.attachShadow({ mode: 'open' });
    try {
      this.#strings = {
        ...this.#strings,
        ...JSON.parse(this.getAttribute('strings') ?? '{}'),
      };
    } catch {
      /* keep defaults */
    }
    this.#store = `consent-banner:${this.getAttribute('notice-url')}`;
    const saved = this.#read();
    this.#principal =
      this.getAttribute('principal') ||
      saved.principal ||
      `visitor-${globalThis.crypto.randomUUID()}`;
    if (saved.decided) setGranted(saved.granted);
    this.#root.addEventListener('click', e => this.#onClick(e));
    this.#show(saved.decided ? 'settings' : 'first');
  }

  #read() {
    try {
      return JSON.parse(localStorage.getItem(this.#store)) ?? {};
    } catch {
      return {};
    }
  }
  #write(next) {
    try {
      localStorage.setItem(
        this.#store,
        JSON.stringify({
          principal: this.#principal,
          decided: true,
          granted: next,
        })
      );
    } catch {
      /* storage blocked: the banner asks again next visit */
    }
  }
  #purposes() {
    return this.getAttribute('purposes')
      .split(',')
      .map(s => s.trim())
      .filter(Boolean);
  }

  #show(layer, messages = []) {
    const t = this.#strings;
    const errors = messages.length
      ? `<div class="err" role="alert">${messages.map(m => `<p>${escapeHtml(m)}</p>`).join('')}</div>`
      : '';
    const body = {
      first: errors + firstLayerHtml(t),
      second: `<consent-notice ${[
        'notice-url',
        'capture-url',
        'lang',
        'languages',
        'strings',
        'actor',
        'custom',
      ]
        .filter(a => this.hasAttribute(a))
        .map(a => `${a}="${escapeHtml(this.getAttribute(a))}"`)
        .join(' ')}
        principal="${escapeHtml(this.#principal)}" channel="${escapeHtml(this.getAttribute('channel') || 'cookie')}" purposes="${escapeHtml(this.getAttribute('purposes'))}"></consent-notice>
        <button type="button" data-act="close">${escapeHtml(t.close)}</button>`,
      settings: `<button type="button" data-act="choose" class="reopen">${escapeHtml(t.settings)}</button>`,
    }[layer];
    setHtml(
      this.#root,
      `<style>${BASE_CSS}
      .bar{position:fixed;inset:auto 0 0 0;z-index:2147483000;max-height:90vh;overflow:auto;background:var(--_bg);border-top:2px solid var(--_border);padding:1rem}
      .three{display:grid;grid-template-columns:repeat(3,1fr);gap:.75rem;max-width:42rem}
      .bar.small{inset:auto auto 1rem 1rem;border:2px solid var(--_border);border-radius:var(--_r);padding:.25rem}
      @media (max-width:30rem){.three{grid-template-columns:1fr}}</style>
      <div class="bar${layer === 'settings' ? ' small' : ''}" role="region" aria-label="${escapeHtml(t.settings)}">${body}</div>`
    );
    const second = this.#root.querySelector('consent-notice');
    second?.addEventListener('consent-captured', e =>
      this.#record(e.detail.response.artefact)
    );
    (layer === 'second'
      ? second
      : this.#root.querySelector('button')
    )?.focus?.();
  }

  #record(artefact) {
    const next = { ...granted };
    for (const p of this.#purposes()) {
      const s = artefact?.purposes?.[p];
      next[p] = !!s && s.state === 'active' && s.valid === true;
    }
    this.#write(next);
    setGranted(next);
    this.dispatchEvent(
      new CustomEvent('consent-captured', {
        detail: { granted: next, artefact },
        bubbles: true,
        composed: true,
      })
    );
  }

  async #onClick(e) {
    const act = e.target.closest('[data-act]')?.dataset.act;
    if (act === 'choose') this.#show('second');
    else if (act === 'close')
      this.#show(this.#read().decided ? 'settings' : 'first');
    else if (act === 'acceptAll' || act === 'rejectAll')
      await this.#decideAll(act === 'acceptAll' ? 'accept' : 'decline');
  }

  async #decideAll(choice) {
    const lang = this.getAttribute('lang') || 'en';
    try {
      const notice = await fetchNotice(this.getAttribute('notice-url'), lang);
      const body = buildCapture({
        principal: this.#principal,
        channel: this.getAttribute('channel') || 'cookie',
        notice,
        choices: this.#purposes().map(purpose => ({ purpose, choice })),
      });
      const res = await postCapture(this.getAttribute('capture-url'), body, {
        key: this.#key(body),
      });
      if (res.ok) {
        this.#record(res.data.artefact);
        return this.#show('settings');
      }
      const labels = Object.fromEntries(
        notice.purposes.map(p => [p.id, p.label])
      );
      this.dispatchEvent(
        new CustomEvent('consent-error', {
          detail: { status: res.status, problem: res.problem },
          bubbles: true,
          composed: true,
        })
      );
      this.#show(
        'first',
        describeProblem(res.status, res.problem, {
          labels,
          lang,
          strings: this.#strings,
        })
      );
    } catch {
      this.#show('first', [this.#strings.down]);
    }
  }
}

if (
  globalThis.customElements &&
  !globalThis.customElements.get('consent-banner')
)
  globalThis.customElements.define('consent-banner', ConsentBanner);
