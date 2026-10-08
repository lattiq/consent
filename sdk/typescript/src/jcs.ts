const MAX_SAFE = Number.MAX_SAFE_INTEGER;

/**
 * Canonical JSON (RFC 8785) for the value set the server writes: objects, arrays, strings,
 * integers within +-(2^53 - 1), booleans and null. Anything else throws, so a document the
 * server could not have signed is never silently canonicalised.
 */
export function canonicalize(value: unknown): string {
  if (value === null) return 'null';
  switch (typeof value) {
    case 'boolean':
      return value ? 'true' : 'false';
    case 'string':
      return JSON.stringify(value);
    case 'number':
      if (!Number.isInteger(value) || Math.abs(value) > MAX_SAFE) {
        throw new RangeError(
          `jcs: ${value} is not an integer within the 2^53 safe range`
        );
      }
      return String(value);
    case 'object': {
      if (Array.isArray(value)) return `[${value.map(canonicalize).join(',')}]`;
      const obj = value as Record<string, unknown>;
      const members = Object.keys(obj)
        .filter(k => obj[k] !== undefined)
        .sort()
        .map(k => `${JSON.stringify(k)}:${canonicalize(obj[k])}`);
      return `{${members.join(',')}}`;
    }
    default:
      throw new TypeError(`jcs: unsupported value of type ${typeof value}`);
  }
}
