// HTML builders for each screen. They take API responses and return strings; every dynamic value goes through esc().

import {
  esc,
  fmtAge,
  fmtCount,
  fmtTime,
  shortHash,
  stateTone,
  sumCounts,
  systemTone,
} from './format.js';

export const badge = (text, tone) =>
  `<span class="badge tone-${esc(tone)}">${esc(text)}</span>`;
export const stateBadge = state => badge(state, stateTone(state));

const table = (head, rows, caption) =>
  `<div class="scroll"><table><caption class="sr">${esc(caption)}</caption><thead><tr>${head
    .map(
      h =>
        `<th scope="col"${h.num ? ' class="num"' : ''}>${esc(h.text ?? h)}</th>`
    )
    .join('')}</tr></thead><tbody>${rows.join('')}</tbody></table></div>`;
const empty = text => `<p class="empty">${esc(text)}</p>`;
const asOf = iso =>
  `<p class="meta">As of <time datetime="${esc(iso)}">${esc(fmtTime(iso))}</time></p>`;
const link = (hash, text) => `<a href="${esc(hash)}">${esc(text)}</a>`;

export function overviewHtml(stats) {
  const purposes = Object.entries(stats.purposes);
  const states = [
    ...new Set(purposes.flatMap(([, p]) => Object.keys(p.by_state))),
  ];
  const rows = purposes.map(
    ([id, p]) =>
      `<tr><th scope="row">${link(`#/consents?purpose=${encodeURIComponent(id)}`, id)}</th>${states
        .map(s => `<td class="num">${fmtCount(p.by_state[s] ?? 0)}</td>`)
        .join('')}<td class="num">${fmtCount(sumCounts(p.by_state))}</td>` +
      `<td class="num">${cell(p.stale_notice)}</td><td class="num">${cell(p.notice_pending)}</td>` +
      `<td class="num">${cell(p.expiring_within_reminder)}</td><td class="num">${cell(p.needs_reconsent)}</td></tr>`
  );
  const head = [
    'Purpose',
    ...states.map(s => ({ text: s, num: true })),
    { text: 'Total', num: true },
    { text: 'Stale notice', num: true },
    { text: 'Notice pending', num: true },
    { text: 'Expiring', num: true },
    { text: 'Needs re-consent', num: true },
  ];
  const unacked = Object.entries(stats.unacknowledged);
  const channels = Object.entries(stats.channels_30d);
  return `${asOf(stats.as_of)}<p class="meta">Config version ${esc(stats.config_version)}. Counts are an hourly snapshot.</p>
<h2>Consents by purpose</h2>${purposes.length ? table(head, rows, 'Consents by purpose and state') : empty('No purposes.')}
<h2>Unacknowledged stops per system</h2>${
    unacked.length
      ? table(
          ['System', { text: 'Pending', num: true }],
          unacked.map(
            ([s, n]) =>
              `<tr><th scope="row">${link('#/systems', s)}</th><td class="num">${badge(fmtCount(n), n > 0 ? 'warn' : 'ok')}</td></tr>`
          ),
          'Unacknowledged stops'
        )
      : empty('No pending acknowledgements.')
  }
<h2>Channels, last 30 days</h2>${
    channels.length
      ? table(
          ['Channel', 'Events'],
          channels.map(
            ([c, counts]) =>
              `<tr><th scope="row">${esc(c)}</th><td>${Object.entries(counts)
                .map(([k, v]) => `${esc(k)} ${fmtCount(v)}`)
                .join(', ')}</td></tr>`
          ),
          'Events by channel'
        )
      : empty('No events.')
  }`;
}

const cell = n => (n > 0 ? badge(fmtCount(n), 'warn') : fmtCount(n));

export function systemsHtml(res, now = new Date()) {
  const rows = res.items.map(s => {
    const u = s.unacknowledged;
    const tone = systemTone(s);
    const status =
      tone === 'bad'
        ? 'Overdue'
        : tone === 'warn'
          ? s.cursor === null
            ? 'Never read'
            : 'Waiting'
          : 'Clear';
    return (
      `<tr class="row-${tone}"><th scope="row">${esc(s.system)}<br><span class="meta">${esc(s.purposes.join(', '))}</span></th>` +
      `<td>${badge(status, tone)}</td><td class="num">${s.cursor === null ? '-' : fmtCount(s.cursor)}</td><td class="num">${fmtCount(s.lag)}</td>` +
      `<td class="num">${esc(fmtTime(s.last_read_at))}</td><td class="num">${fmtCount(u.total)}</td><td class="num">${fmtCount(u.overdue)}</td>` +
      `<td class="num">${u.oldest_at ? esc(fmtAge(u.oldest_at, now)) : '-'}</td></tr>`
    );
  });
  const head = [
    'System',
    'Status',
    { text: 'Cursor', num: true },
    { text: 'Lag', num: true },
    { text: 'Last read', num: true },
    { text: 'Unacknowledged', num: true },
    { text: 'Overdue', num: true },
    { text: 'Oldest unacked', num: true },
  ];
  return (
    `<p class="meta">Feed head ${fmtCount(res.head)}. Overdue means a stop has waited past the server's limit (default 1 hour).</p>` +
    (rows.length
      ? table(head, rows, 'Systems')
      : empty('No systems configured.'))
  );
}

export function consentsHtml(res, filters, purposes, pagerHtml) {
  const opts = (list, sel, blank) =>
    `${blank ? `<option value="">${esc(blank)}</option>` : ''}${list
      .map(
        v =>
          `<option value="${esc(v)}"${v === sel ? ' selected' : ''}>${esc(v)}</option>`
      )
      .join('')}`;
  const states = ['active', 'superseded', 'expired', 'declined', 'withdrawn'];
  const form = `<form id="filters" class="filters"><label>Purpose <select name="purpose" required>${opts(purposes, filters.purpose, 'Choose')}</select></label>
<label>State <select name="state">${opts(states, filters.state, 'Any')}</select></label>
<label class="check"><input type="checkbox" name="notice_pending"${filters.notice_pending ? ' checked' : ''}> Notice pending</label>
<label class="check"><input type="checkbox" name="stale_notice"${filters.stale_notice ? ' checked' : ''}> Stale notice</label>
<button type="submit">Show</button></form>`;
  if (!res)
    return `${form}${empty('Choose a purpose to list its principals.')}`;
  const rows = res.items.map(
    i =>
      `<tr><th scope="row">${link(`#/person/${encodeURIComponent(i.principal)}`, i.principal)}</th><td>${stateBadge(i.state)}</td>` +
      `<td class="num">${esc(i.purpose_version)}</td><td class="num">${esc(fmtTime(i.expires))}</td><td class="num">${esc(fmtTime(i.grace_ends))}</td></tr>`
  );
  return `${form}${asOf(res.as_of)}${rows.length ? table(['Principal', 'State', { text: 'Purpose version', num: true }, { text: 'Expires', num: true }, { text: 'Grace ends', num: true }], rows, 'Principals') : empty('No principals match.')}${pagerHtml}`;
}

export function pagerHtml(hasPrevious, hasNextPage, page) {
  return (
    `<nav class="pager" aria-label="Pages"><button type="button" data-page="prev"${hasPrevious ? '' : ' disabled'}>Previous</button>` +
    `<span>Page ${esc(page)}</span><button type="button" data-page="next"${hasNextPage ? '' : ' disabled'}>Next</button></nav>`
  );
}

export function artefactHtml(a) {
  const rows = Object.entries(a.purposes).map(
    ([id, p]) =>
      `<tr><th scope="row">${esc(id)}<br><span class="meta">${esc(p.label)}</span></th><td>${stateBadge(p.state)}</td>` +
      `<td>${badge(p.valid ? 'valid' : 'not valid', p.valid ? 'ok' : 'bad')}${p.reason ? ` <span class="meta">${esc(p.reason)}</span>` : ''}</td>` +
      `<td>${esc(p.legal_basis)}${p.clause ? ` ${esc(p.clause)}` : ''}</td><td class="num">${esc(p.purpose_version ?? '-')}</td>` +
      `<td>${esc(p.channel ?? '-')}</td><td class="num">${esc(fmtTime(p.since))}</td><td class="num">${esc(fmtTime(p.until ?? p.expires))}</td>` +
      `<td>${p.notice_pending ? badge('notice pending', 'warn') : ''} ${p.stale_notice ? badge('stale notice', 'warn') : ''}</td></tr>`
  );
  return `<dl class="facts"><div><dt>Principal</dt><dd>${esc(a.principal)}</dd></div><div><dt>Child or ward</dt><dd>${a.child_or_ward ? 'yes' : 'no'}</dd></div>
<div><dt>Events in chain</dt><dd>${fmtCount(a.chain.n)}</dd></div><div><dt>Chain head</dt><dd><code title="${esc(a.chain.head ?? '')}">${esc(shortHash(a.chain.head))}</code></dd></div>
<div><dt>Config version</dt><dd>${esc(a.config_version)}</dd></div><div><dt>As of</dt><dd>${esc(fmtTime(a.as_of))}</dd></div></dl>
${table(['Purpose', 'State', 'Validity', 'Basis', { text: 'Version', num: true }, 'Channel', { text: 'Since', num: true }, { text: 'Until', num: true }, 'Flags'], rows, 'Consent artefact')}`;
}

const eventDetail = e =>
  [
    e.purpose &&
      `${e.purpose}${e.purpose_version ? ` v${e.purpose_version}` : ''}`,
    e.choice,
    e.channel && `via ${e.channel}`,
    e.actor && `by ${e.actor.type}${e.actor.id ? ` ${e.actor.id}` : ''}`,
    e.stale_notice && 'stale notice',
    e.template,
    e.to_system && `to ${e.to_system}`,
  ]
    .filter(Boolean)
    .join(', ');

export function eventsHtml(items) {
  if (!items.length) return empty('No events.');
  return `<ol class="timeline">${items
    .map(
      e =>
        `<li><span class="n">#${esc(e.n)}</span><div><strong>${esc(e.type)}</strong> <span class="meta">${esc(fmtTime(e.at))} - ${esc(e.system)}</span>` +
        `<br>${esc(eventDetail(e))}</div></li>`
    )
    .join('')}</ol>`;
}

export function checksHtml(items) {
  if (!items.length) return empty('No checks recorded.');
  return table(
    ['Time', 'System', 'Purpose', 'Result'],
    items.map(
      c =>
        `<tr><td>${esc(fmtTime(c.at))}</td><th scope="row">${esc(c.system)}</th><td>${esc(c.purpose)}</td>` +
        `<td>${badge(c.valid ? 'valid' : 'refused', c.valid ? 'ok' : 'bad')}${c.reason ? ` <span class="meta">${esc(c.reason)}</span>` : ''}</td></tr>`
    ),
    'Checks'
  );
}

export function verifyHtml(r) {
  const failed = new Set(r.failures.map(f => f.check));
  const list = r.checks
    .map(
      c =>
        `<li>${badge(failed.has(c) ? 'fail' : 'pass', failed.has(c) ? 'bad' : 'ok')} ${esc(c)}</li>`
    )
    .join('');
  const fails = r.failures
    .map(
      f =>
        `<li>${esc(f.check)}: ${esc(f.message)}${f.event_id ? ` (event ${esc(f.event_id)})` : ''}</li>`
    )
    .join('');
  return `<div class="verify" role="status"><p>${badge(r.ok ? 'Verified' : 'Verification failed', r.ok ? 'ok' : 'bad')}</p><ul class="plain">${list}</ul>${fails ? `<ul>${fails}</ul>` : ''}</div>`;
}

export function versionsHtml(res, selected) {
  if (!res.items.length) return empty('No published versions.');
  return table(
    [{ text: 'Version', num: true }, 'Hash', 'Published', 'By'],
    res.items.map(
      v =>
        `<tr${v.version === selected ? ' aria-current="true"' : ''}>` +
        `<th scope="row" class="num">${link(`#/config/${v.version}`, `v${v.version}`)}</th><td><code title="${esc(v.hash)}">${esc(shortHash(v.hash))}</code></td>` +
        `<td>${esc(fmtTime(v.published_at))}</td><td>${esc(v.published_by)}</td></tr>`
    ),
    'Config versions'
  );
}

const labelOf = label =>
  typeof label === 'string'
    ? label
    : (label?.en ?? Object.values(label ?? {})[0] ?? '');

export function versionHtml(v) {
  const cfg = v.config ?? {};
  const purposes = (cfg.purposes ?? []).map(
    p =>
      `<tr><th scope="row">${esc(p.id)}<br><span class="meta">${esc(labelOf(p.label))}</span></th><td class="num">${esc(p.version)}</td>` +
      `<td>${esc(p.legal_basis)}${p.clause ? ` ${esc(p.clause)}` : ''}</td><td>${p.mandatory ? 'mandatory' : 'optional'}</td><td>${esc(p.validity ?? 'until withdrawn')}</td>` +
      `<td>${esc((p.data_items ?? []).join(', '))}</td><td>${esc((p.systems ?? []).join(', '))}</td><td>${esc(p.status ?? '')}</td></tr>`
  );
  const notices = Object.entries(v.notices ?? {}).flatMap(([id, byVersion]) =>
    Object.entries(byVersion).flatMap(([ver, byLang]) =>
      Object.entries(byLang).map(
        ([lang, n]) =>
          `<tr><th scope="row">${esc(id)}</th><td class="num">${esc(ver)}</td><td>${esc(lang)}</td><td><code title="${esc(n.hash)}">${esc(shortHash(n.hash))}</code></td>` +
          `<td><details><summary>Text</summary><pre>${esc(n.text)}</pre></details></td></tr>`
      )
    )
  );
  const policy = Object.entries(cfg.policy ?? {})
    .map(
      ([k, val]) =>
        `<div><dt>${esc(k)}</dt><dd>${esc(typeof val === 'object' ? JSON.stringify(val) : val)}</dd></div>`
    )
    .join('');
  return `<h2>Version ${esc(v.version)}</h2><p class="meta">Published ${esc(fmtTime(v.published_at))} by ${esc(v.published_by)}. Hash <code>${esc(shortHash(v.hash))}</code></p>
<h3>Policy</h3>${policy ? `<dl class="facts">${policy}</dl>` : empty('No policy block.')}
<h3>Purposes</h3>${purposes.length ? table(['Purpose', { text: 'Version', num: true }, 'Basis', 'Kind', 'Validity', 'Data items', 'Systems', 'Status'], purposes, 'Purposes') : empty('No purposes.')}
<h3>Notices</h3>${notices.length ? table(['Notice', { text: 'Version', num: true }, 'Language', 'Hash', 'Text'], notices, 'Notices') : empty('No rendered notices.')}`;
}
