export type Choice = 'accept' | 'decline';
export type Method = 'screen' | 'read_aloud' | 'api' | 'import';
export type State =
  | 'active'
  | 'declined'
  | 'withdrawn'
  | 'expired'
  | 'superseded'
  | 'never_asked';
export type Basis = 'consent' | 'legitimate_use' | 'law';

export interface Actor {
  type: 'principal' | 'guardian' | 'operator';
  id?: string;
  verification?: { method: string; place?: string; reference: string };
}

export interface NoticeRef {
  id: string;
  version: number;
  language: string;
  hash: string;
  privacy_policy_hash?: string;
}

export interface CaptureRequest {
  principal: string;
  actor: Actor;
  channel: string;
  method: Method;
  choices: { purpose: string; choice: Choice; preselected?: boolean }[];
  child_or_ward?: boolean;
  recorded_by?: { subject: string };
  notice?: NoticeRef;
  import?: { source: string; original_at: string };
  custom?: Record<string, unknown>;
}

export interface ConsentEvent {
  id: string;
  type: string;
  at: string;
  principal: string;
  n: number;
  prev: string | null;
  config_version: number;
  system: string;
  purpose?: string;
  [field: string]: unknown;
}

export interface ArtefactPurpose {
  label: string;
  state: State;
  valid: boolean;
  basis?: Basis;
  reason?: string;
  until?: string;
  legal_basis: 'consent' | 'legitimate_use';
  [field: string]: unknown;
}

export interface Artefact {
  schema: 'consent-artefact/1';
  fiduciary: { id: string; name: string };
  principal: string;
  child_or_ward: boolean;
  as_of: string;
  chain: { n: number; head: string | null };
  config_version: number;
  purposes: Record<string, ArtefactPurpose>;
  signature: string;
}

export interface CaptureResult {
  events: ConsentEvent[];
  artefact: Artefact;
}

export interface CheckResult {
  principal: string;
  purpose: string;
  valid: boolean;
  basis?: Basis;
  until?: string;
  reason?: string;
}

export interface NoticeSentRequest {
  notice: NoticeRef;
  channel: string;
  actor: Actor;
  recorded_by?: { subject: string };
}

export interface RenderedNotice {
  id: string;
  version: number;
  language: string;
  languages: string[];
  hash: string;
  privacy_policy_hash?: string;
  text: string;
  current: boolean;
  [field: string]: unknown;
}

export interface FeedEntry {
  seq: number;
  ack_required: boolean;
  event: ConsentEvent;
}

export interface FeedPage {
  items: FeedEntry[];
  next_cursor: number;
  head: number;
}

export interface AckResult {
  acknowledged: number;
  rejected: string[];
}

export interface Jwk {
  kty: string;
  crv: string;
  kid: string;
  x: string;
  alg: string;
  use: string;
  created_at: string;
  retired_at?: string;
}

export interface Jwks {
  keys: Jwk[];
}

/** A signed evidence export (`consent-evidence/1`). */
export interface Evidence {
  schema: string;
  exported_at: string;
  fiduciary: { id: string; name: string };
  principal: string;
  chain: { n: number; head: string | null };
  notices: {
    id: string;
    version: number;
    language: string;
    hash: string;
    privacy_policy_hash?: string;
    text: string;
  }[];
  events: ConsentEvent[];
  artefact: Artefact;
  signature: string;
  [field: string]: unknown;
}
