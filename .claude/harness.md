# Harness config

Read by the `/harness:*` skills and briefs (see the plugin's CONVENTIONS.md). Owned by this project — edit freely.
To change a whole brief/adapter instead, copy it to `.claude/harness/<same path>` (it replaces the plugin file).

## Tracker
tracker: github
forge: github

## Commands
test: `make test`
static: `go vet ./...`
format: `gofmt -l .`
build: `make build`
setup-worktree: 
test-affected: `go test -count=1 {packages}`

## Scripts
test_file_glob: `**/*_test.go`
red_check_test_cmd: `go test -count=1`
exclude_from_size: `:(exclude,glob)**/*_test.go` `:!go.sum`

## Branch & commits
branch types: fix|feature|refactor|chore
branch: `<type>/<ticket>-<slug>`, lowercase, ≤ 60 chars after the type
commit types: feat|fix|docs|style|refactor|perf|test|chore|ci
titles: commit subjects, PR titles and ticket titles (incl. triage and split-off tickets) are all Conventional Commits: `<type>: <what>`, optional one-word scope, lowercase after the colon, ≤ 72 chars
max subject length: 72
ticket id in commit subject: no
breaking changes: `<type>!: <what>` or `<type>(<scope>)!: <what>` in commit subjects, PR titles and ticket titles, when users must change something to upgrade (a documented CLI flag, command, key binding, config key, on-disk format or machine-read output is removed or changes incompatibly); `scripts/release.sh` reads it from the commit subject as a major bump (v2+ is refused without `MAJOR=1`)
Co-Authored-By: Claude <noreply@anthropic.com>

## Plan-first triggers
Plan first when any of these hold:
- blast radius: an exported function with many callers, a change to a core interface, a change in a UI/event-loop message flow
- hard to undo: config schema, on-disk cache/history/state format, a documented CLI flag or key binding, an external JSON/wire contract
- multiple real designs (new package vs existing, sync vs background work)
- needs sequencing (several PRs, deprecation period)
- data loss involved (deleting files, closing sessions)

## Self-check
Before every commit — none of:
- invented functions or methods (verify they exist)
- swallowed errors or `_ =` added to silence one
- a helper duplicating an existing one (grep first)
- a goroutine without a way to stop it; a data race on shared state (go through the owning loop/messages)
- shelling out with an unquoted/unvalidated string
- `//nolint` or skipped tests to make a check pass
- `go get` / `go mod tidy` / hand-edited `go.mod`/`go.sum` (a dependency change is an open question)

## Test conventions
- Table-driven; goal-first (specify behavior, edge cases, error paths), one behavior per test, assert behavior not internals.
- Deterministic and independent: `t.TempDir()`, `t.Setenv`, `t.Helper()`; no `time.Sleep`, real clock, network, or the user's real config dir / services without a fake; no package-level shared mutable state or order dependence.
- Never touch the user's real environment (config dir, mounted volumes, network).
- Cover error paths and boundary values when the diff adds logic that warrants them.

## Review triggers
<!-- project-specific "a human must review this PR" cases for /harness:triage-prs, one per line (paths in CODEOWNERS count already) -->

## Never
- Change dependencies without approval.
- Add `//nolint`, skip tests, or loosen a check to get green.
- Run `gofmt` over the whole tree in a feature diff — format only the files you changed.

## Models
implementer_model: sonnet    <!-- sonnet (default) | opus: run the whole implementer session on opus -->
