// Optional runtime config. `config.json` next to index.html may set `{"apiBase": "/v1"}`. Without the file
// the console falls back to <meta name="api-base"> in index.html, then to /v1.

const SAFE_BASE = /^(\/(?!\/)|https?:\/\/)/;

/**
 * @param {typeof fetch} fetchFn
 * @param {string} [url]
 * @returns {Promise<{ apiBase?: string }>}
 */
export async function loadConfig(fetchFn, url = 'config.json') {
  try {
    const res = await fetchFn(url, {
      headers: { Accept: 'application/json' },
      cache: 'no-store',
    });
    if (!res.ok) return {};
    const config = await res.json();
    return typeof config?.apiBase === 'string' && SAFE_BASE.test(config.apiBase)
      ? { apiBase: config.apiBase.replace(/\/+$/, '') }
      : {};
  } catch {
    return {};
  }
}
