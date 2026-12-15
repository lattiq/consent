# Changelog

All notable changes to this project are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Before 1.0, a minor version may
break the API, the database schema or the evidence format. Each such change is marked
**Breaking** with what to do about it.

## [Unreleased]

## [0.1.0]

The first public release.

### Added

- Consent server for India's DPDP Act: one Go binary and one Postgres database.
- Capture, check, change, renew and withdraw consent through one versioned HTTP API, described in `api/openapi.yaml`.
- Per-person hash-chained events, and signed artefacts and evidence exports that verify offline.
- Change feed with acknowledgements, so downstream systems hear about withdrawals and expiry.
- Config files for purposes, notices, systems and policy, published as immutable versions. Notice templates in English and the 22 Eighth Schedule languages.
- Background jobs for expiry, re-consent grace, reminders, the check digest, stats and partitions, run by one elected leader.
- System API keys with scopes, and staff sign-in through any OIDC provider with four roles.
- Embeddable web components for notices, consent management and banners, and a read-only staff console.
- Client SDKs with offline evidence verification in Go, Python, TypeScript and Java.
- Bruno collection covering every API operation.
- `make quickstart`: Postgres and a server with the lending example in Docker, with a link to the API reference that carries a demo key, so Try it works in two minutes.
- The server serves its OpenAPI document at `GET /openapi.yaml`, and with `--docs` an API reference with Try it at `/docs`, built on Scalar. A workflow publishes the same reference to GitHub Pages on each release.
- Docker image, Compose file, Helm chart and Prometheus alert rules.

[Unreleased]: https://github.com/lattiq/consent/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/lattiq/consent/releases/tag/v0.1.0
