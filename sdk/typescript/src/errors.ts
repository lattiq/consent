/** One member of a problem's `errors` array. */
export interface ProblemDetail {
  code?: string;
  purpose?: string;
  path?: string;
  message?: string;
  [field: string]: unknown;
}

/** The fields of an RFC 9457 problem+json body. */
export interface Problem {
  type?: string;
  title?: string;
  status?: number;
  detail?: string;
  instance?: string;
  errors?: ProblemDetail[];
}

const PREFIX = 'urn:lattiq:consent:problem:';

/** Raised for every non-2xx response. Network failures and timeouts are not wrapped. */
export class ConsentError extends Error {
  readonly status: number;
  readonly type: string;
  readonly title: string;
  readonly detail?: string;
  readonly instance?: string;
  readonly errors: ProblemDetail[];
  /** The wait the server asked for in `Retry-After`, in milliseconds; set on a 429 rate_limited. */
  readonly retryAfterMs?: number;

  constructor(status: number, problem: Problem = {}, retryAfterMs?: number) {
    const title = problem.title ?? `HTTP ${status}`;
    super(problem.detail ? `${title}: ${problem.detail}` : title);
    this.name = 'ConsentError';
    this.status = problem.status ?? status;
    this.type = problem.type ?? 'about:blank';
    this.title = title;
    this.detail = problem.detail;
    this.instance = problem.instance;
    this.errors = problem.errors ?? [];
    this.retryAfterMs = retryAfterMs;
  }

  /** The problem slug, for example `capture_refused` or `in_progress`. Empty when the type is not ours. */
  get code(): string {
    return this.type.startsWith(PREFIX) ? this.type.slice(PREFIX.length) : '';
  }
}
