# Architecture decision records

| ADR | Decision |
| --- | --- |
| [0001](0001-lazy-state.md) | State is derived at read time, not fanned out on publish |
| [0002](0002-feed-sequencer.md) | Feed order is assigned by a sequencer job into an insert-only feed table |
| [0003](0003-evidence-chain-and-signing.md) | Per-principal hash chain, JCS without floats, detached Ed25519 JWS with key validity windows |
| [0004](0004-check-path.md) | Checks read the primary, cache nothing but config, log synchronously, and are anchored daily |
| [0005](0005-one-capture-endpoint.md) | One capture endpoint; event types derived from prior state |
| [0006](0006-config-bundle.md) | Config is published as an immutable bundle with author-declared versions |
| [0007](0007-messages-on-feed.md) | Acknowledgements and reminders are message events on the feed |
| [0008](0008-authentication.md) | Authentication: bearer system keys and direct OIDC for staff |
| [0009](0009-packaging.md) | Packaging: one binary, a distroless image, Helm and Compose, signed releases |
| [0010](0010-stack-and-dependencies.md) | Stack and dependency budget |
| [0011](0011-opaque-principal-ids.md) | Principal ids are opaque pseudonyms |
| [0012](0012-package-layout.md) | Package layout by layer |
| [0013](0013-opentelemetry-metrics.md) | OpenTelemetry for metrics, with a Prometheus exporter |

Format: `# ADR NNNN: title`, then `**Status:**` (Proposed, Accepted, or Superseded by NNNN), `**Date:**` and `**Related:**` (requirement IDs or design sections). Sections: Context, Decision, Consequences, Alternatives considered. Keep each under 60 lines. Do not edit an accepted ADR to change its decision: add an `## Amendment YYYY-MM-DD` block for a small change, or write a new ADR that supersedes it and link both ways.
