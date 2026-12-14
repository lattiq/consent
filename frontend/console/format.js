// Pure helpers: escaping, time and count formatting, and the colour tone of states and systems.

const ESCAPES = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#39;',
};

export const esc = value =>
  String(value ?? '').replace(/[&<>"']/g, c => ESCAPES[c]);

const RFC3339 =
  /^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})(?::\d{2}(?:\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/;

/** "2026-10-08T10:15:00+05:30" becomes "2026-10-08 10:15 +05:30". The server's own offset is kept, never the browser's. */
export function fmtTime(iso) {
  if (!iso) return '-';
  const m = RFC3339.exec(iso);
  return m ? `${m[1]} ${m[2]} ${m[3] === 'Z' ? 'UTC' : m[3]}` : String(iso);
}

/** Elapsed time between two instants as the two largest units, e.g. "3d 4h", "2h 12m", "45s". */
export function fmtAge(fromIso, now = new Date()) {
  const from = Date.parse(fromIso);
  if (Number.isNaN(from)) return '-';
  let s = Math.max(0, Math.floor((now.getTime() - from) / 1000));
  /** @type {[string, number][]} */
  const units = [
    ['d', 86400],
    ['h', 3600],
    ['m', 60],
    ['s', 1],
  ];
  const parts = [];
  for (const [name, size] of units) {
    const n = Math.floor(s / size);
    s -= n * size;
    if (n > 0 || parts.length) parts.push(`${n}${name}`);
    if (parts.length === 2) break;
  }
  return parts.length ? parts.join(' ') : '0s';
}

const COUNT = new Intl.NumberFormat('en-IN');
export const fmtCount = n => (Number.isFinite(n) ? COUNT.format(n) : '-');

/** "sha256:3d1e9b7c5a2f...0e9d": the algorithm, eight leading and four trailing hex digits. */
export function shortHash(hash) {
  const m = /^(sha256:)([0-9a-f]{64})$/.exec(hash ?? '');
  return m ? `${m[1]}${m[2].slice(0, 8)}…${m[2].slice(-4)}` : (hash ?? '-');
}

/** Tone of a consent state: ok, warn, bad or muted. The UI always prints the state too, so colour is never the only signal. */
export function stateTone(state) {
  switch (state) {
    case 'active':
      return 'ok';
    case 'superseded':
    case 'expired':
      return 'warn';
    case 'withdrawn':
    case 'declined':
      return 'bad';
    default:
      return 'muted';
  }
}

/** Tone of one /v1/systems row (WDR-6): red when any stop is overdue, amber when stops wait or the feed was never read. */
export function systemTone(item) {
  if (item.unacknowledged.overdue > 0) return 'bad';
  if (item.unacknowledged.total > 0 || item.cursor === null) return 'warn';
  return 'ok';
}

export const sumCounts = counts =>
  Object.values(counts ?? {}).reduce((a, b) => a + b, 0);

/** One line for a problem+json body, falling back to the HTTP status. */
export function problemText(status, problem) {
  const slug =
    typeof problem?.type === 'string' ? problem.type.split(':').pop() : '';
  const head = problem?.title || `HTTP ${status}`;
  return [
    head,
    slug && slug !== head ? `(${slug})` : '',
    problem?.detail ? `: ${problem.detail}` : '',
  ]
    .join(' ')
    .replace(' :', ':')
    .trim();
}
