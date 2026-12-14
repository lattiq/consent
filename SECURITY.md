# Security policy

## Reporting a vulnerability

Report a vulnerability privately through GitHub: open the repository's **Security** tab and
choose **Report a vulnerability**
([direct link](https://github.com/lattiq/consent/security/advisories/new)). Do not open a public
issue, discussion or pull request for a vulnerability.

Include the version or commit, what you did, what you expected and what happened. A proof of
concept helps. Please do not test against a deployment you do not run.

You will get an acknowledgement within 3 working days and a first assessment within 10. A fix
for a confirmed issue is released before details are published, and the report is credited unless
you ask otherwise.

## Supported versions

| Version | Security fixes |
| --- | --- |
| 0.1.x | Yes |
| main | Yes, until the fix is released |

Before 1.0, only the latest minor release gets fixes. After 1.0, the latest minor release gets
security fixes, and the previous minor release gets them for 90 days.

## What counts

In scope:

- Any way to make the check path answer valid for a withdrawn, expired or never-granted consent.
- Any way to alter, insert, remove or reorder events, or to forge an artefact or export, without
  the verifier reporting a failure, given the database writer has no signing key.
- Authentication or authorisation bypass: acting as another system, using a scope or role the
  credential does not hold, or reading data without a credential.
- Injection, cross-site scripting or path traversal in the server, the CLI, the web components
  or the console.
- A crash or unbounded resource use from a single request.
- Secrets or personal data written to logs or problem responses.
- A flaw in an SDK verifier that accepts a document the server verifier rejects.

Out of scope:

- A database administrator rewriting a chain. The product makes this detectable through
  exports held elsewhere; it does not prevent it. See `docs/security.md`.
- Missing TLS on the listener, or the lack of a global rate limit. Run it behind a gateway. The server has an optional per-instance limiter, off by default (`--rate-limit-ip`, `--rate-limit-caller`).
- Issues that need a leaked signing key, API key or staff token, other than the gaps in
  revocation and rotation behaviour that the design describes.
- Findings in dependencies that the code does not call, and findings in the Go standard library
  fixed by building with the latest patch release.
- Denial of service by volume alone.

The threat model, the review record and the tool results are in `docs/security.md`.
