import { canonicalize } from './jcs.ts';
import type { Evidence, Jwks } from './types.ts';

export type CheckName =
  | 'signature'
  | 'event_hashes'
  | 'chain_links'
  | 'chain_head'
  | 'artefact_signature'
  | 'notice_hashes';

export interface Failure {
  check: CheckName;
  message: string;
  event_id?: string;
}

export interface Report {
  ok: boolean;
  checks: CheckName[];
  failures: Failure[];
}

const CHECKS: CheckName[] = [
  'signature',
  'event_hashes',
  'chain_links',
  'chain_head',
  'artefact_signature',
  'notice_hashes',
];
const SCHEMA = 'consent-evidence/1';
const encoder = new TextEncoder();

/**
 * Verifies a signed evidence export with no network access, running the six checks of design
 * section 11 in the order of `CheckName`. It does not replay the events to re-derive the
 * artefact; that is server-side: post the document to `POST /v1/evidence/verify` or use
 * `consent evidence verify`.
 */
export async function verify(document: Evidence, jwks: Jwks): Promise<Report> {
  const failures: Failure[] = [];
  const fail = (check: CheckName, message: string, event_id?: string) =>
    failures.push(event_id ? { check, message, event_id } : { check, message });

  if (document.schema !== SCHEMA)
    fail('signature', `schema "${document.schema}" is not ${SCHEMA}`);
  await checkSignature('signature', document, document.exported_at, jwks, fail);
  const hashes = await checkEventHashes(document, fail);
  checkChain(document, hashes, fail);
  await checkSignature(
    'artefact_signature',
    document.artefact,
    document.artefact.as_of,
    jwks,
    fail
  );
  await checkNotices(document, fail);
  return { ok: failures.length === 0, checks: CHECKS, failures };
}

type Fail = (check: CheckName, message: string, eventId?: string) => void;

/** Verifies the detached JWS over `object` without its `signature` member, and that `when` lies in the key's window. */
async function checkSignature(
  check: 'signature' | 'artefact_signature',
  object: { signature: string },
  when: string,
  jwks: Jwks,
  fail: Fail
): Promise<void> {
  const { signature, ...unsigned } = object;
  let payload: string;
  try {
    payload = canonicalize(unsigned);
  } catch (e) {
    return fail(check, `canonicalise: ${(e as Error).message}`);
  }
  const parts = typeof signature === 'string' ? signature.split('.') : [];
  if (parts.length !== 3 || parts[1] !== '' || !parts[0] || !parts[2]) {
    return fail(check, 'not a detached compact JWS');
  }
  let header: { alg?: unknown; kid?: unknown; b64?: unknown; crit?: unknown };
  try {
    header = JSON.parse(new TextDecoder().decode(base64urlDecode(parts[0])));
  } catch {
    return fail(check, 'malformed protected header');
  }
  if (header.alg !== 'EdDSA')
    return fail(check, `alg "${String(header.alg)}", want EdDSA`);
  if (header.b64 !== false) return fail(check, 'b64 must be false');
  if (JSON.stringify(header.crit) !== '["b64"]')
    return fail(check, 'crit must be ["b64"]');

  const key = jwks.keys.find(k => k.kid === header.kid);
  if (!key) return fail(check, `unknown kid "${String(header.kid)}"`);
  const at = Date.parse(when);
  if (Number.isNaN(at)) return fail(check, 'timestamp is not valid');
  if (
    at < Date.parse(key.created_at) ||
    (key.retired_at !== undefined && at >= Date.parse(key.retired_at))
  ) {
    return fail(check, `key "${key.kid}" is not valid at ${when}`);
  }
  try {
    const pub = await crypto.subtle.importKey(
      'raw',
      base64urlDecode(key.x),
      'Ed25519',
      false,
      ['verify']
    );
    const input = encoder.encode(`${parts[0]}.${payload}`);
    if (
      !(await crypto.subtle.verify(
        'Ed25519',
        pub,
        base64urlDecode(parts[2]),
        input
      ))
    ) {
      fail(check, `signature invalid for kid "${key.kid}"`);
    }
  } catch (e) {
    fail(check, `key "${key.kid}": ${(e as Error).message}`);
  }
}

async function checkEventHashes(
  doc: Evidence,
  fail: Fail
): Promise<(string | null)[]> {
  const hashes: (string | null)[] = [];
  for (const [i, ev] of doc.events.entries()) {
    if (ev.n !== i + 1)
      fail(
        'event_hashes',
        `event at position ${i + 1} carries n = ${ev.n}`,
        ev.id
      );
    if (ev.principal !== doc.principal)
      fail(
        'event_hashes',
        `event belongs to principal "${ev.principal}"`,
        ev.id
      );
    try {
      hashes.push(await sha256Hash(canonicalize(ev)));
    } catch (e) {
      hashes.push(null);
      fail('event_hashes', (e as Error).message, ev.id);
    }
  }
  return hashes;
}

function checkChain(
  doc: Evidence,
  hashes: (string | null)[],
  fail: Fail
): void {
  doc.events.forEach((ev, i) => {
    if (i === 0 && ev.prev !== null && ev.prev !== undefined) {
      fail('chain_links', 'first event carries prev', ev.id);
    } else if (i > 0 && (hashes[i - 1] === null || ev.prev !== hashes[i - 1])) {
      fail('chain_links', `prev does not match the hash of event ${i}`, ev.id);
    }
  });
  const last = hashes.length > 0 ? hashes[hashes.length - 1] : null;
  if (doc.chain.n !== doc.events.length) {
    fail(
      'chain_head',
      `chain.n is ${doc.chain.n} but the document holds ${doc.events.length} events`
    );
  }
  if (hashes.length === 0 && doc.chain.head !== null)
    fail('chain_head', 'head set on an empty chain');
  if (hashes.length > 0 && doc.chain.head !== last)
    fail('chain_head', 'head does not match the hash of the last event');
  if (
    doc.artefact.chain.n !== doc.chain.n ||
    doc.artefact.chain.head !== doc.chain.head
  ) {
    fail('chain_head', 'artefact chain differs from the document chain');
  }
}

async function checkNotices(doc: Evidence, fail: Fail): Promise<void> {
  for (const n of doc.notices) {
    if ((await sha256Hash(n.text)) !== n.hash) {
      fail(
        'notice_hashes',
        `notice ${n.id} version ${n.version} (${n.language}) does not hash to ${n.hash}`
      );
    }
  }
  for (const ev of doc.events) {
    const ref = ev.notice as
      | {
          id: string;
          version: number;
          language: string;
          hash: string;
          privacy_policy_hash?: string;
        }
      | undefined;
    if (!ref) continue;
    const found = doc.notices.some(
      n =>
        n.id === ref.id &&
        n.version === ref.version &&
        n.language === ref.language &&
        n.hash === ref.hash &&
        (!ref.privacy_policy_hash ||
          n.privacy_policy_hash === ref.privacy_policy_hash)
    );
    if (!found) {
      fail(
        'notice_hashes',
        `event references notice ${ref.id} version ${ref.version} (${ref.language}) ${ref.hash}, which the document does not carry`,
        ev.id
      );
    }
  }
}

async function sha256Hash(text: string): Promise<string> {
  const digest = new Uint8Array(
    await crypto.subtle.digest('SHA-256', encoder.encode(text))
  );
  return `sha256:${Array.from(digest, b => b.toString(16).padStart(2, '0')).join('')}`;
}

function base64urlDecode(s: string): Uint8Array<ArrayBuffer> {
  const bin = atob(s.replace(/-/g, '+').replace(/_/g, '/'));
  return Uint8Array.from(bin, c => c.charCodeAt(0));
}
