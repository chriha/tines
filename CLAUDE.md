# tines

Go CLI/TUI (`github.com/chriha/tines`). Docs: README.md.

## Commands
- test: `make test` · static: `go vet ./...` · format: `gofmt -l .` · build: `make build` (outputs `bin/tines`)
- Keep in sync with `.claude/harness.md` § Commands.

## Layout
- `cmd/tines` — entry point
- `internal/` — application packages

## Conventions
- Table-driven tests; no dependency changes without approval; never touch the user's real config dir or mounts in tests.

## Git
- Branches: `<type>/<id>-<slug>`; Conventional Commits for commit subjects, PR titles and ticket titles (`<type>: <what>`, e.g. `feat: add scheduled runs`); PRs closed via the tracker's closing keyword. Agents open drafts and never merge or mark ready.
- Breaking changes: `<type>!: <what>` (or `<type>(<scope>)!: <what>`) in commit subjects, PR titles and ticket titles, when users must change something to upgrade: a documented CLI flag, command, key binding, config key, on-disk format or machine-read output is removed or changes incompatibly. `scripts/release.sh` reads it from the commit subject as a major bump (v2+ is refused without `MAJOR=1`).

## Agent workflow
Ticket pipeline via the `harness` plugin: `/harness:ticket`, `/harness:work`, `/harness:review`, `/harness:work-on-comments`.
Project config: `.claude/harness.md`; overrides: `.claude/harness/`.
