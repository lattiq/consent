// Starts the API reference. The same page is served by the server at /docs and published
// read-only to GitHub Pages.
//
// Try it sends requests to /v1 on this page's origin, as the spec's server says. That only
// works when a Consent server answers here, so the page checks /healthz first. Anywhere else
// the page is a read-only reference.

/* global Scalar */

async function serverAnswers() {
  try {
    const res = await fetch('healthz', { cache: 'no-store' });
    return res.ok;
  } catch {
    return false;
  }
}

// The quickstart links to /docs#key=<demo key> so Try it works at once. The part after # never
// leaves the browser. The key is read, then removed from the address bar and history. This runs
// before the Scalar script loads, so Scalar never sees the key as a route.
function keyFromLink() {
  const match = /^#key=(ck_[A-Za-z0-9_]+)$/.exec(location.hash);
  if (!match) return undefined;
  history.replaceState(null, '', location.pathname + location.search);
  return match[1];
}

const key = keyFromLink();

// A key link opened in a tab already showing /docs only changes the fragment, which does not
// reload the page. Reload so the key is picked up.
window.addEventListener('hashchange', () => {
  if (location.hash.startsWith('#key=')) location.reload();
});

// Scalar loads after this script, so start once the page has loaded.
window.addEventListener('load', async () => {
  const live = await serverAnswers();
  Scalar.createApiReference('#app', {
    url: 'openapi.yaml',
    // Without a server here, code samples name a local server instead of this page's host.
    ...(live
      ? {}
      : {
          servers: [
            {
              url: 'http://localhost:8080/v1',
              description: 'Local server (quickstart)',
            },
          ],
        }),
    ...(live && key
      ? {
          authentication: {
            preferredSecurityScheme: 'systemKey',
            securitySchemes: { systemKey: { token: key } },
          },
        }
      : {}),
    hideClientButton: !live,
    hideTestRequestButton: !live,
    // Requests go straight to the server, never through Scalar's hosted proxy.
    proxyUrl: '',
    // Keys stay in this tab. Nothing is written to local storage.
    persistAuth: false,
    // No calls to Scalar's services.
    telemetry: false,
    agent: { disabled: true },
    mcp: { disabled: true },
    showDeveloperTools: 'never',
  });
});
