# Example: lending app

A complete config for a fictional lender with four purposes, one notice in English and Hindi, and five systems.

```
consent config validate examples/lending/config.yaml
consent config publish  examples/lending/config.yaml --server http://localhost:8080
```

Notice files sit under `content/notices/<lang>/onboarding.md` next to the config and follow the repository-wide template convention: `{{name}}` variables and one `{{#purposes}} ... {{/purposes}}` section (docs/design.md section 10). The English file is `content/notices/en/standard.md` with one sentence added; a fiduciary normally copies a shipped template and edits it.
