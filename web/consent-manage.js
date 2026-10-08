// <consent-manage>: shows one person's current consent state (GET /v1/principals/{id} through the
// fiduciary's proxy) and lets them withdraw any one purpose with one tap and one confirm.
import {
  BASE_CSS,
  ElementBase,
  STRINGS,
  buildCapture,
  describeProblem,
  escapeHtml,
  fetchNotice,
  formatDate,
  isRtl,
  keyer,
  postCapture,
  setHtml,
} from './consent-notice.js';

export const MANAGE = {
  title: 'Your consents',
  withdraw: 'Withdraw',
  confirm: 'Confirm withdrawal',
  keep: 'Keep it',
  ask: p =>
    `Withdraw consent for "${p}"? This stops it from now on. It does not undo use of your data before today.`,
  law: clause =>
    `Continues without your consent under the law${clause ? ` (section ${clause})` : ''}, so there is nothing to withdraw.`,
  since: d => `since ${d}`,
  empty: 'There are no consents to show.',
  retry: 'Try again',
  done: p => `Consent for "${p}" withdrawn.`,
  guardianNote:
    'This account is for a child or ward. A parent or guardian must make changes.',
  askGuardian: 'Ask your parent or guardian to change this',
};

// One purpose. Withdrawal is one tap on "Withdraw" plus one tap on "Confirm withdrawal"; legitimate-use purposes have no button,
// and a child or ward is pointed to a parent or guardian instead.
export function rowHtml(
  id,
  p,
  { t, name, asking, lang = 'en', childOrWard = false }
) {
  const date = iso => formatDate(iso, lang);
  const e = escapeHtml;
  let detail,
    action = '';
  if (p.legal_basis === 'legitimate_use') detail = t.law(p.clause);
  else {
    detail = [
      t.state[p.state] ?? p.state,
      p.since && p.state === 'active' ? t.since(date(p.since)) : '',
      p.expires && p.state === 'active' ? t.until(date(p.expires)) : '',
      p.grace_ends && p.state === 'superseded'
        ? t.until(date(p.grace_ends))
        : '',
      p.continues_after_withdrawal
        ? t.because(p.continues_after_withdrawal)
        : '',
    ]
      .filter(Boolean)
      .join(', ');
    if (
      p.valid &&
      p.basis === 'consent' &&
      ['active', 'superseded'].includes(p.state)
    ) {
      action = childOrWard
        ? `<p class="muted">${e(t.askGuardian)}</p>`
        : asking
          ? `<p>${e(t.ask(name))}</p><div class="opts"><button type="button" class="primary" data-act="confirm" data-id="${e(id)}">${e(t.confirm)}</button><button type="button" data-act="keep">${e(t.keep)}</button></div>`
          : `<button type="button" data-act="ask" data-id="${e(id)}" aria-label="${e(`${t.withdraw}: ${name}`)}">${e(t.withdraw)}</button>`;
    }
  }
  return `<li><fieldset id="p-${e(id)}"><legend>${e(name)}</legend><p class="muted">${e(detail)}</p>${action}</fieldset></li>`;
}

class ConsentManage extends ElementBase {
  #root;
  #t = { ...STRINGS, ...MANAGE };
  #artefact = null;
  #labels = {};
  #asking = null;
  #key = keyer();

  connectedCallback() {
    this.#root = this.attachShadow({ mode: 'open' });
    try {
      this.#t = {
        ...this.#t,
        ...JSON.parse(this.getAttribute('strings') ?? '{}'),
      };
    } catch {
      /* keep defaults */
    }
    this.#root.addEventListener('click', e => this.#onClick(e));
    this.#load();
  }

  // The notice label is in the page language; the artefact label is in the person's last notice language.
  #name(id) {
    return this.#labels[id] ?? this.#artefact?.purposes?.[id]?.label ?? id;
  }
  get #lang() {
    return this.getAttribute('lang') || 'en';
  }
  #fail(messages) {
    setHtml(
      this.#root.querySelector('#msg'),
      messages
        .map(m => `<p class="err" role="alert">${escapeHtml(m)}</p>`)
        .join('')
    );
  }

  async #load() {
    const principal = this.getAttribute('principal');
    try {
      if (this.getAttribute('notice-url')) {
        const n = await fetchNotice(
          this.getAttribute('notice-url'),
          this.#lang
        );
        this.#labels = Object.fromEntries(n.purposes.map(p => [p.id, p.label]));
      }
    } catch {
      /* purpose ids are shown when labels are unavailable */
    }
    try {
      const res = await fetch(
        this.getAttribute('state-url').replace(
          '{principal}',
          encodeURIComponent(principal)
        ),
        { headers: { accept: 'application/json' } }
      );
      if (!res.ok)
        throw Object.assign(new Error('state'), { status: res.status });
      this.#artefact = await res.json();
      this.#render();
    } catch (e) {
      setHtml(
        this.#root,
        `<style>${BASE_CSS}</style><section class="card"><p class="err" role="alert">${escapeHtml(describeProblem(e.status ?? 0, null, { strings: this.#t })[0])}</p>
        <button type="button" data-act="reload">${escapeHtml(this.#t.retry)}</button></section>`
      );
      this.dispatchEvent(
        new CustomEvent('consent-error', {
          detail: { kind: 'state', status: e.status ?? 0 },
          bubbles: true,
          composed: true,
        })
      );
    }
  }

  #render() {
    const t = this.#t,
      a = this.#artefact;
    const rows = Object.entries(a.purposes)
      .map(([id, p]) =>
        rowHtml(id, p, {
          t,
          name: this.#name(id),
          asking: this.#asking === id,
          lang: this.#lang,
          childOrWard: a.child_or_ward,
        })
      )
      .join('');
    setHtml(
      this.#root,
      `<style>${BASE_CSS}ul{list-style:none;padding:0;margin:0}</style>
      <section class="card" dir="${isRtl(this.#lang) ? 'rtl' : 'ltr'}" lang="${escapeHtml(this.#lang)}"><h2>${escapeHtml(t.title)}</h2>
      ${a.child_or_ward ? `<p class="muted">${escapeHtml(t.guardianNote)}</p>` : ''}
      <div id="msg" tabindex="-1" aria-live="polite"></div><ul>${rows || `<li>${escapeHtml(t.empty)}</li>`}</ul></section>`
    );
    this.#root
      .querySelector(this.#asking ? '[data-act=confirm]' : '#msg')
      ?.focus?.();
  }

  async #onClick(e) {
    const btn = e.target.closest('[data-act]');
    if (!btn) return;
    const { act, id } = btn.dataset;
    if (act === 'reload') return this.#load();
    if (act === 'ask' || act === 'keep') {
      this.#asking = act === 'ask' ? id : null;
      this.#render();
      return this.#root
        .querySelector(`#p-${CSS.escape(id ?? '')} button`)
        ?.focus?.();
    }
    if (act !== 'confirm') return;
    btn.disabled = true;
    const body = buildCapture({
      principal: this.getAttribute('principal'),
      actor: this.#json('actor') ?? { type: 'principal' },
      recordedBy: this.getAttribute('recorded-by'),
      channel: this.getAttribute('channel') || 'web',
      choices: [{ purpose: id, choice: 'decline' }],
    });
    const res = await postCapture(this.getAttribute('capture-url'), body, {
      key: this.#key(body),
    });
    this.#asking = null;
    if (!res.ok) {
      this.#render();
      this.dispatchEvent(
        new CustomEvent('consent-error', {
          detail: {
            kind: 'capture',
            status: res.status,
            problem: res.problem,
            request: body,
          },
          bubbles: true,
          composed: true,
        })
      );
      return this.#fail(
        describeProblem(res.status, res.problem, {
          labels: this.#labels,
          lang: this.#lang,
          strings: this.#t,
        })
      );
    }
    this.#artefact = res.data.artefact;
    this.#render();
    setHtml(
      this.#root.querySelector('#msg'),
      `<p role="status">${escapeHtml(this.#t.done(this.#name(id)))}</p>`
    );
    this.dispatchEvent(
      new CustomEvent('consent-captured', {
        detail: { request: body, response: res.data },
        bubbles: true,
        composed: true,
      })
    );
  }

  #json(name) {
    try {
      return JSON.parse(this.getAttribute(name));
    } catch {
      return null;
    }
  }
}

if (
  globalThis.customElements &&
  !globalThis.customElements.get('consent-manage')
)
  globalThis.customElements.define('consent-manage', ConsentManage);
