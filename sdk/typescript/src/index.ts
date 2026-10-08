export type { ClientOptions, FollowOptions, WriteOptions } from './client.ts';
export { ConsentClient, Feed } from './client.ts';
export type { Problem, ProblemDetail } from './errors.ts';
export { ConsentError } from './errors.ts';
export { canonicalize } from './jcs.ts';
export type * from './types.ts';
export type { CheckName, Failure, Report } from './verify.ts';
export { verify } from './verify.ts';
