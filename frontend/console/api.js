// Thin client for the /v1 API. The staff bearer token lives in sessionStorage only. When none is set the
// requests carry no Authorization header, which is the mode for a reverse proxy that injects it.

import { problemText } from './format.js';

const KEY = 'clm.console.token';

export class ApiError extends Error {
  constructor(status, problem) {
    super(problemText(status, problem));
    this.status = status;
    this.problem = problem;
  }
}

/**
 * The `exp` claim of a JWT in seconds, or null for an opaque token or one that does not decode.
 * @param {string} token
 * @returns {number | null}
 */
export function tokenExpiry(token) {
  const part = token.split('.')[1];
  if (!part) return null;
  try {
    const claims = JSON.parse(
      new TextDecoder().decode(
        Uint8Array.from(atob(part.replace(/-/g, '+').replace(/_/g, '/')), c =>
          c.charCodeAt(0)
        )
      )
    );
    return Number.isFinite(claims?.exp) ? claims.exp : null;
  } catch {
    return null;
  }
}

/**
 * Keeps the staff token for the tab. A token whose `exp` has passed is removed on the next read, and
 * `expired()` tells the screen why it is gone.
 * @param {Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>} storage
 * @param {() => number} [now] milliseconds since the epoch
 */
export function tokenStore(storage, now = Date.now) {
  let lapsed = false;
  const guard = (fn, fallback) => {
    try {
      return fn();
    } catch {
      return fallback;
    }
  };
  return {
    get: () => {
      const token = guard(() => storage.getItem(KEY) ?? '', '');
      const exp = token ? tokenExpiry(token) : null;
      if (exp !== null && exp * 1000 <= now()) {
        guard(() => storage.removeItem(KEY));
        lapsed = true;
        return '';
      }
      return token;
    },
    set: token => {
      lapsed = false;
      guard(() =>
        token ? storage.setItem(KEY, token) : storage.removeItem(KEY)
      );
    },
    clear: () => {
      lapsed = false;
      guard(() => storage.removeItem(KEY));
    },
    /** True when the last token was dropped because it had expired. */
    expired: () => lapsed,
  };
}

export function queryString(query = {}) {
  const pairs = Object.entries(query).filter(
    ([, v]) => v !== undefined && v !== null && v !== ''
  );
  return pairs.length
    ? `?${new URLSearchParams(pairs.map(([k, v]) => [k, String(v)]))}`
    : '';
}

export const REQUEST_TIMEOUT_MS = 30000;

/**
 * `request` resolves to `{ data, text }`: the parsed JSON body and the exact text received (kept for
 * evidence downloads). Every request ends after 30 seconds. `signal` is read per request, so the caller
 * can cancel everything in flight when the screen changes.
 * @param {{ base?: string, token?: () => string, fetchFn?: typeof fetch, signal?: () => AbortSignal | undefined }} options
 */
export function createClient({
  base = '/v1',
  token = () => '',
  fetchFn = globalThis.fetch.bind(globalThis),
  signal = () => undefined,
} = {}) {
  /**
   * @param {string} method
   * @param {string} path
   * @param {{ query?: Record<string, unknown>, body?: unknown }} options
   */
  async function request(method, path, { query, body } = {}) {
    const headers = { Accept: 'application/json, application/problem+json' };
    const bearer = token();
    if (bearer) headers.Authorization = `Bearer ${bearer}`;
    let payload;
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      payload = typeof body === 'string' ? body : JSON.stringify(body);
    }
    const timeout = AbortSignal.timeout(REQUEST_TIMEOUT_MS);
    const outer = signal();
    let res;
    try {
      res = await fetchFn(`${base}${path}${queryString(query)}`, {
        method,
        headers,
        body: payload,
        signal: outer ? AbortSignal.any([timeout, outer]) : timeout,
      });
    } catch (err) {
      if (err.name === 'TimeoutError')
        throw new ApiError(0, {
          title: 'The API did not answer in time',
          detail: `No response after ${REQUEST_TIMEOUT_MS / 1000} seconds.`,
        });
      if (err.name === 'AbortError')
        throw new ApiError(0, { title: 'Request cancelled' });
      throw new ApiError(0, {
        title: 'Cannot reach the API',
        detail: err.message,
      });
    }
    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch {
      /* non-JSON error body from a proxy */
    }
    if (!res.ok)
      throw new ApiError(res.status, data ?? { title: text.slice(0, 200) });
    return { data, text };
  }
  const seg = encodeURIComponent;
  return {
    request,
    stats: () => request('GET', '/stats'),
    systems: () => request('GET', '/systems'),
    principals: query => request('GET', '/principals', { query }),
    artefact: id => request('GET', `/principals/${seg(id)}`),
    events: (id, query) =>
      request('GET', `/principals/${seg(id)}/events`, { query }),
    checks: (id, query) =>
      request('GET', `/principals/${seg(id)}/checks`, { query }),
    evidence: (id, checks) =>
      request('GET', `/principals/${seg(id)}/evidence`, {
        query: { checks: checks ? 'true' : undefined },
      }),
    verify: evidenceText =>
      request('POST', '/evidence/verify', { body: evidenceText }),
    versions: () => request('GET', '/config/versions'),
    version: v => request('GET', `/config/versions/${seg(v)}`),
  };
}
