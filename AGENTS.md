# AGENTS.md

Instructions for AI coding agents (Codex, Cursor, Copilot, Gemini, ...). The full project guide is [`CLAUDE.md`](CLAUDE.md); read it before larger changes.

## Database migrations (must follow)

Full guide: [`docs/migrations.md`](docs/migrations.md).

- Create migrations only with `cd services/<svc> && make migrate-create NAME=<snake_case>`. Never hand-number a file or copy an existing `000NNN_` one.
- Versions are UTC timestamps (`20261210074500_create_mst_item.up.sql`); names are lowercase `snake_case`; every `up` has a `down`.
- Before pushing: `make migration-lint BASE=upstream/main` from the repo root. Rule R8 fails when a new migration is not newer than main, because golang-migrate silently skips it. Fix it by re-creating the unmerged pair with `make migrate-create`.
- Never edit or rename a merged migration. Schema `public` only, no cross-service SQL ([ADR 0001](docs/adr/0001-one-database-per-service.md)).
