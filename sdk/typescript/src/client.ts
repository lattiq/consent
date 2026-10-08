import { ConsentError, type Problem } from './errors.ts';
import type {
  AckResult,
  Artefact,
  CaptureRequest,
  CaptureResult,
  CheckResult,
  ConsentEvent,
  Evidence,
  FeedEntry,
  FeedPage,
  Jwks,
  NoticeSentRequest,
  RenderedNotice,
} from './types.ts';

export interface ClientOptions {
  /** Server origin, for example `https://consent.example.com`. The `/v1` prefix is added. */
  baseUrl: string;
  /** A system key (`ck_<id>_<secret>`) or an OIDC bearer token. */
  token?: string;
  /** Per-request timeout in milliseconds. Default 10000. */
  timeoutMs?: number;
  /** Appended to the default `lattiq-consent-ts/<version>` user agent. */
  userAgent?: string;
  /** Replaces the global `fetch`, for tests or a proxy. */
  fetch?: typeof fetch;
  /**
   * How many times a request answered 429 is sent again after the server's `Retry-After` wait.
   * Default 2; 0 turns retrying off. A 429 is refused before the server does any work, so a
   * retry is always safe. A wait over 30 seconds is not taken: the error is thrown with
   * `retryAfterMs` set.
   */
  maxRetries?: number;
  /** Replaces the retry wait, for tests. */
  sleep?: (ms: number) => Promise<void>;
}

export interface WriteOptions {
  /** Sent as `Idempotency-Key`. A fresh UUID is generated when omitted. */
  idempotencyKey?: string;
}

export interface FollowOptions {
  /** Last `seq` already processed. Default 0. */
  cursor?: number;
  /** Delay between reads once caught up. Default 2000 ms. */
  intervalMs?: number;
  /** Aborting resolves `follow` after the entry in flight. */
  signal?: AbortSignal;
}

const USER_AGENT = 'lattiq-consent-ts/1.0.0';

/** The longest `Retry-After` the client sleeps through. */
const MAX_RETRY_WAIT_MS = 30_000;

export class ConsentClient {
  readonly #base: string;
  readonly #token?: string;
  readonly #timeoutMs: number;
  readonly #userAgent: string;
  readonly #fetch: typeof fetch;
  readonly #maxRetries: number;
  readonly #sleep: (ms: number) => Promise<void>;

  constructor(opts: ClientOptions) {
    this.#base = `${opts.baseUrl.replace(/\/+$/, '')}/v1`;
    this.#token = opts.token;
    this.#timeoutMs = opts.timeoutMs ?? 10_000;
    this.#userAgent = opts.userAgent
      ? `${USER_AGENT} ${opts.userAgent}`
      : USER_AGENT;
    this.#fetch = opts.fetch ?? globalThis.fetch.bind(globalThis);
    this.#maxRetries = Math.max(opts.maxRetries ?? 2, 0);
    this.#sleep = opts.sleep ?? (ms => sleep(ms));
  }

  /** Records choices. The request is atomic and idempotent under `idempotencyKey`. */
  capture(
    req: CaptureRequest,
    opts: WriteOptions = {}
  ): Promise<CaptureResult> {
    return this.#request('POST', '/captures', { body: req, write: opts });
  }

  /** Checks every principal against every purpose. Results come back in request order. */
  async check(
    principals: string[],
    purposes: string[]
  ): Promise<CheckResult[]> {
    const out = await this.#request<{ results: CheckResult[] }>(
      'POST',
      '/checks',
      { body: { principals, purposes } }
    );
    return out.results;
  }

  artefact(principal: string): Promise<Artefact> {
    return this.#request('GET', `/principals/${encodeURIComponent(principal)}`);
  }

  /** Yields a principal's events in chain order, following cursors. */
  async *history(
    principal: string,
    limit?: number
  ): AsyncGenerator<ConsentEvent> {
    let cursor: string | null = null;
    do {
      const page: { items: ConsentEvent[]; next_cursor: string | null } =
        await this.#request(
          'GET',
          `/principals/${encodeURIComponent(principal)}/events`,
          { query: { cursor, limit } }
        );
      yield* page.items;
      cursor = page.next_cursor;
    } while (cursor !== null);
  }

  /** Records that the s.5(2) notice was sent. Returns the event and the purposes whose `notice_pending` cleared. */
  noticeSent(
    principal: string,
    req: NoticeSentRequest,
    opts: WriteOptions = {}
  ): Promise<{ event: ConsentEvent; cleared: string[] }> {
    return this.#request(
      'POST',
      `/principals/${encodeURIComponent(principal)}/notice-sent`,
      { body: req, write: opts }
    );
  }

  /** Fetches the notice text and the hash a capture must submit. Defaults to the current version. */
  notice(
    id: string,
    language: string,
    version?: number
  ): Promise<RenderedNotice> {
    return this.#request('GET', `/notices/${encodeURIComponent(id)}`, {
      query: { lang: language, version },
    });
  }

  /** Reads one page of the change feed after `cursor`. */
  readFeed(cursor = 0, limit?: number): Promise<FeedPage> {
    return this.#request('GET', '/feed', { query: { cursor, limit } });
  }

  /** Iterates the feed from `cursor` until it is caught up. The caller persists `cursor`. */
  feed(cursor = 0, limit?: number): Feed {
    return new Feed(c => this.readFeed(c, limit), cursor);
  }

  /** Acknowledges that processing stopped for these events. */
  ack(eventIds: string[], opts: WriteOptions = {}): Promise<AckResult> {
    return this.#request('POST', '/feed/acks', {
      body: { events: eventIds },
      write: opts,
    });
  }

  /**
   * Polls the feed and calls `handler` for each entry in order. After the handler resolves for an
   * entry that requires acknowledgement, the event is acknowledged. A handler that throws stops
   * `follow` with that error, leaving the entry unacknowledged. Resolves when `signal` aborts.
   */
  async follow(
    handler: (entry: FeedEntry) => void | Promise<void>,
    opts: FollowOptions = {}
  ): Promise<void> {
    const feed = this.feed(opts.cursor ?? 0);
    while (!opts.signal?.aborted) {
      for await (const entry of feed) {
        await handler(entry);
        if (entry.ack_required) await this.ack([entry.event.id]);
        if (opts.signal?.aborted) return;
      }
      await sleep(opts.intervalMs ?? 2000, opts.signal);
    }
  }

  evidence(
    principal: string,
    opts: { checks?: boolean } = {}
  ): Promise<Evidence> {
    return this.#request(
      'GET',
      `/principals/${encodeURIComponent(principal)}/evidence`,
      { query: { checks: opts.checks ? true : undefined } }
    );
  }

  /** The public signing keys. Needs no credentials. */
  jwks(): Promise<Jwks> {
    return this.#request('GET', '/jwks');
  }

  async #request<T>(
    method: string,
    path: string,
    o: {
      body?: unknown;
      query?: Record<string, string | number | boolean | null | undefined>;
      write?: WriteOptions;
    } = {}
  ): Promise<T> {
    const url = new URL(this.#base + path);
    for (const [k, v] of Object.entries(o.query ?? {})) {
      if (v !== undefined && v !== null) url.searchParams.set(k, String(v));
    }
    const headers: Record<string, string> = {
      Accept: 'application/json, application/problem+json',
      'User-Agent': this.#userAgent,
    };
    if (this.#token) headers.Authorization = `Bearer ${this.#token}`;
    if (o.body !== undefined) headers['Content-Type'] = 'application/json';
    if (o.write)
      headers['Idempotency-Key'] =
        o.write.idempotencyKey ?? crypto.randomUUID();

    for (let tries = 0; ; tries++) {
      const res = await this.#fetch(url, {
        method,
        headers,
        body: o.body === undefined ? undefined : JSON.stringify(o.body),
        signal: AbortSignal.timeout(this.#timeoutMs),
      });
      const text = await res.text();
      if (res.ok) return JSON.parse(text) as T;
      const err = problemError(res, text);
      const wait = err.retryAfterMs ?? 1000;
      if (
        res.status !== 429 ||
        tries >= this.#maxRetries ||
        wait > MAX_RETRY_WAIT_MS
      )
        throw err;
      await this.#sleep(Math.max(wait, 1000));
    }
  }
}

function problemError(res: Response, text: string): ConsentError {
  const retryAfter = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
  const retryAfterMs = Number.isNaN(retryAfter) ? undefined : retryAfter * 1000;
  let problem: Problem = {};
  try {
    problem = JSON.parse(text) as Problem;
  } catch {
    problem = {
      title: res.statusText || undefined,
      detail: text.slice(0, 200) || undefined,
    };
  }
  return new ConsentError(res.status, problem, retryAfterMs);
}

/**
 * Async iterable over the change feed. `cursor` is the `seq` of the last entry yielded, or the
 * server's `next_cursor` once a page is consumed; persist it to resume. Iteration ends when
 * the cursor reaches the feed head.
 */
export class Feed implements AsyncIterable<FeedEntry> {
  cursor: number;
  readonly #read: (cursor: number) => Promise<FeedPage>;

  constructor(read: (cursor: number) => Promise<FeedPage>, cursor: number) {
    this.#read = read;
    this.cursor = cursor;
  }

  async *[Symbol.asyncIterator](): AsyncGenerator<FeedEntry> {
    for (;;) {
      const page = await this.#read(this.cursor);
      for (const entry of page.items) {
        this.cursor = entry.seq;
        yield entry;
      }
      this.cursor = page.next_cursor;
      if (this.cursor >= page.head) return;
    }
  }
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise(resolve => {
    if (signal?.aborted) return resolve();
    const done = () => {
      clearTimeout(timer);
      signal?.removeEventListener('abort', done);
      resolve();
    };
    const timer = setTimeout(done, ms);
    signal?.addEventListener('abort', done);
  });
}
