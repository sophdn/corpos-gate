# corpos-gate

A stack-agnostic gate orchestrator, and the diff-coverage report. You describe a repo's quality gate once, as
data in a `gate.yml`, and one tool runs it: formatting, vetting, linting,
building, tests, a coverage floor, and a vulnerability scan. It drives the
repo's own tools — `gofmt` and `go test` for Go, `tsc`, `eslint`, and `vitest`
or `jest` for TypeScript, `ruff` and `pytest` for Python — so the gate matches
how the project is already built.

It replaces the bespoke `precommit.sh` that every repo grows on its own. Instead
of a shell script per project, there is one orchestrator and a small adapter per
language.

## Why it exists

Four repos, four hand-written pre-commit scripts, each drifting from the others.
A coverage check here, a lint rule there, the same secret-scanning grep copied
into all of them. corpos-gate is the one place that logic lives. A repo declares
which checks it wants and at which stage, and the orchestrator turns that into an
ordered plan and runs it.

## The design

**One declarative `gate.yml`.** It names the stack, the build units, and the
enabled checks with their stage. Parsing is strict: an unknown key is an error,
not a silent no-op. So is a known key on a check that does not read it:
`lint: { race: true }` fails to load, and the error names the key, the check,
the stack, and the keys that check does read. A short config for a Go repo:

```yaml
stack: go
units:
  - dir: .
checks:
  format: { enabled: true, tier: pre-commit }
  vet:    { enabled: true, tier: pre-commit }
  build:  { enabled: true, tier: pre-commit }
  test:   { enabled: true, tier: pre-push }
```

**Three tiers, nested.** `pre-commit` is the fast gate you keep under a few
seconds. `pre-push` is a superset: every pre-commit check plus the slower ones,
the full test suite and the coverage floor. `ci` adds the slowest checks, such
as mutation testing. A `pre-push` run always includes the pre-commit checks, so
a check can never be skipped by running a higher tier.

**Per-stack adapters that run the app's own tools.** The Go adapter runs
`gofmt`, `go vet`, `golangci-lint`, `deadcode`, `nilaway`, a root-proof test
guard, `go build`, and `go test` with a coverage floor. The TypeScript adapter
runs `tsc`, `eslint`, and the project's `vitest`
or `jest`, gating on the four istanbul coverage metrics. The Python adapter runs
`ruff` and `pytest` with a coverage floor. What happens when a needed tool is
absent depends on the adapter: the Go and Python adapters report `SKIP` with an
install hint rather than failing, while the TypeScript adapter drives its tools
through `npx --no-install` and fails loudly. Either way a green `PASS` line
always means the check actually ran — a skip shows as `SKIP`, never as `PASS`.

**Stack-agnostic git checks.** Some checks guard any repo regardless of
language: a secret or private key entering a diff, a repo-local git identity that
would misattribute every commit, and `shellcheck` over tracked shell files. One
of them, `gate-tamper`, compares the staged `gate.yml` against the committed one
and refuses a commit that weakens the gate — a removed check or a lowered
coverage floor. Weakening the gate is the cheapest path to green, so the gate
guards itself.

**`corpos-gate init` aligns to the app you point it at.** It detects the stack,
writes a starter `gate.yml` that drives that stack's tools, and seeds the
coverage floor from the app's own config where one exists: a `jest`
`coverageThreshold`, or `coverage.py`'s `fail_under`. Where no such setting
exists, it leaves the floor unset rather than inventing a number. Then it prints
what it detected and where each threshold came from.

**A sans-IO core.** The orchestrator injects the command runner, so every
check's command construction is unit-tested with a fake runner that records the
calls and spawns no process. The external dependencies are a YAML parser,
a TOML parser, and `golang.org/x/sys` for the host lock. The suite holds itself
to a 95% coverage floor, aggregate and per-package (currently 98.2% overall;
`internal/gate` 98.8%, `cmd/corpos-gate` 96.8%, `internal/scan` 97.8%,
`internal/gitenv`, `internal/hostlock` and `internal/langpolicy` 100%).
Reproduce with:

```sh
go test ./... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1
```

## Prerequisites

corpos-gate drives the app's own tools rather than bundling its own, so the
tools a repo's enabled checks call must be on `PATH`. corpos-gate itself needs
only Go to build.

- **Go lint** — the `lint` check runs `golangci-lint`. Pin the release on the
  check, and the gate runs exactly that version via `go run`, so nothing needs
  installing:

  ```yaml
  checks:
    lint: { enabled: true, tier: pre-commit, golangci_version: v2.14.0 }
  ```

  Without a pin, the check uses the `golangci-lint` on `PATH` or under
  `$(go env GOPATH)/bin`, and fails if it is absent: a lint stage that passes
  because the linter never ran would hide every finding.
- **Go dead code and nil safety** — the `deadcode` and `nilaway` checks are
  whole-program analyses that run after lint. Each needs its version pinned
  (`deadcode_version`, `nilaway_version`); the gate runs exactly that release
  via `go run`, and an enabled check without its pin is a config error.
  `deadcode` is strict: tests are not roots, so code only tests reach is
  reported (delete it, or move it into a `_test.go` file). It ignores the go
  command's own notices, such as `go: downloading ...` on a cold module cache,
  and fails on any other line it does not recognise. `nilaway` is scoped to the
  unit's own module and fails on findings unless `report_only: true` is set.
  Both take `exemptions`, unit-relative paths each with a required reason. A
  `deadcode` exemption ending in `.go` names a single file; `nilaway` exempts
  whole packages only:

  ```yaml
  checks:
    deadcode:
      enabled: true
      tier: pre-commit
      deadcode_version: v0.50.0
      exemptions:
        - { path: internal/legacy, reason: "kept as a parity reference" }
        - { path: internal/plan/planner.go, reason: "not wired yet" }
    nilaway: { enabled: true, tier: pre-commit, nilaway_version: v0.0.0-20260918162853-acb8859b9031 }
  ```
- **TypeScript** — the adapter drives `tsc` (typecheck), `eslint` (lint), and
  the project's `vitest` or `jest` (coverage), each via `npx --no-install`.
- **Python** — the adapter drives `ruff` (format + lint), `mypy` (typecheck),
  and `pytest` with `pytest-cov` (coverage).

## Quickstart

Install the binary:

```sh
go install github.com/sophdn/corpos-gate/cmd/corpos-gate@latest
```

Point it at a repo. `init` detects the stack, writes a starter `gate.yml`, and
installs gate-only git hooks:

```sh
cd your-project
corpos-gate init
```

See the plan without running it, then run a tier:

```sh
corpos-gate plan --tier=pre-push
corpos-gate run  --tier=pre-commit
```

Emergency bypass is git-native (`git commit --no-verify`); the hooks do nothing
to defeat it.

### The pre-push hook: `corpos-gate pre-push`

The pre-commit hook `init` writes runs `corpos-gate run --tier=pre-commit`. The
pre-push hook is one line, `exec corpos-gate pre-push "$@"`, and the subcommand
owns what git hands a pre-push hook: the remote name and URL as arguments, and
one `<local ref> <local sha> <remote ref> <remote sha>` line per pushed ref on
stdin.

```sh
corpos-gate pre-push [--config <path>] [--skip <a,b>] [--refuse-remote <a,b>] [<remote> <url>]
```

- A push whose every ref is a deletion (an all-zeros local sha) skips the gate
  and exits 0: it adds no commits, and gating it would block deleting a merged
  branch while the tree has an unrelated failure. A push that adds or moves any
  ref still runs the gate.
- `--refuse-remote` takes comma-separated substrings. A push to a remote URL
  that contains one is refused before the gate runs, for a remote that only a
  CI job may publish to. Deleting a branch there is still allowed.
- Otherwise it runs the `pre-push` tier, exactly as `run --tier=pre-push` does,
  forwarding `--config` and `--skip`. Run by hand with no stdin, it gates.

### Heavy runs share one host lock

A `pre-push` or `ci` run takes an exclusive file lock before its checks start,
so two heavy runs on one machine (two repos, or two worktrees) take turns
instead of running two full test suites at once. Under that doubled load,
tests with timeouts can fail on a tree that passes alone. A `pre-commit` run
takes no lock, and a cached pass never waits. A run that waits more than two
seconds says so on stderr, naming the lock file.

The lock is `<user cache dir>/corpos-gate/run.lock` (the system temp dir when
that cannot be created), or `$CORPOS_GATE_LOCK_DIR/run.lock`. The operating
system releases it when the holder exits, so a crashed run never blocks the
next. A run started from inside the holder, such as a custom check that runs
`corpos-gate run --tier=pre-push`, sees `CORPOS_GATE_LOCK_HELD` naming the held
lock and runs at once instead of waiting on its own parent.

## What a run leaves behind

### The verdict cache

One change is often gated several times on the same tree: a manual run, the
commit hook, the push hook. A green run inside a git repo therefore records a
pass, keyed on everything that decides the verdict:

- the working tree, untracked files included, as the checks see it on disk;
- the staged tree and the `HEAD` tree;
- the bytes of `gate.yml`;
- the gate binary itself (with its version stamps blanked, so a rebuild of the
  same source matches);
- the tier and the set of skipped checks;
- the values of the environment variables custom checks declare, and of the
  variables the coverage check's `test_env` names (see below).

A later run with the same key prints `cached PASS` and exits 0 without running
a check. A pass at a wider tier satisfies a narrower one: a `pre-push` pass
covers `pre-commit`, never the reverse. Failures are never cached, a record
expires after 12 hours, and a run whose tree changed while the checks ran is not
cached. When `CI` is set, the gate neither reads nor writes the cache.
`--no-cache` forces a full run and still records the pass.

The pass records live under the repository's shared git dir
(`<git-common-dir>/corpos-gate/passes/`), so a linked worktree with an identical
tree reuses a pass from another worktree.

`corpos-gate key --tier=<tier> [--skip a,b | --only a,b]` prints that key (64
hex characters) and runs nothing. A wrapper script that runs its own stages
around the gate can store its own pass under the same key and skip those
stages on a repeat of the same inputs. It exits 1 outside a git working tree
and 2 on a usage error. Whether to trust a remembered pass is the wrapper's
decision; the gate itself never trusts one under `CI`.

### `last-run.json` and failure logs

Every run writes `<git-dir>/corpos-gate/last-run.json` and names it on its
last line. `<git-dir>` is the per-worktree git dir, so worktrees never share
these files. The summary holds the tier, the verdict (`pass`, `fail`, `error`
or `cached-pass`), each check's status (`PASS`, `FAIL`, `SKIP` with its
reason, `ERROR`, `NOT-RUN` or `CACHED`) and duration, the first failing check
and its error lines, each missed coverage floor with its margin, and two
metrics: `coverage_pct` and `mutation_score`, parsed from the coverage and
mutation checks' output, or `-1` when that check did not run or printed no
value.

A failing run also keeps its full output under
`<git-dir>/corpos-gate/failures/` for 14 days, and prints that path. If a later
run of the same inputs passes, the gate prints a flake line naming the check
and the saved log, so a fail-then-pass on an unchanged tree leaves evidence
instead of being retried away.

### Running some checks: `--skip` and `--only`

`--skip=a,b` drops checks from the tier's plan. `--only=a,b` keeps the named
checks and drops every other check in the tier, so one check can be re-run with
the gate's own config. A name `--only` gives that is not in the tier's plan is
a usage error (exit 2), and the two flags cannot be combined. Both work on
`plan` and `run`, and each skip set is its own cache key.

### Custom checks

A `custom:` entry runs a shell command at a tier and fails on a non-zero exit:

```yaml
custom:
  - { name: types-fresh, cmd: "scripts/check-types.sh", tier: pre-commit, env: [SIBLING_DIR] }
```

`env` lists the environment variables the command's verdict depends on. Their
values join the cache key, as a short digest so no value is stored, so a run
under another value is never served the old pass and a fail-then-pass across
the change is not called a flake.

A custom check that exits 0 and prints a line starting with `GATE-SKIP:`
reports `SKIP` instead of `PASS`, with the rest of that line as the reason.
A skip is never cached, because why a script skipped (a missing tool, say)
is outside the cache key. A non-zero exit is still a failure, marker or not.

### Go coverage settings

The Go `coverage` check runs `go test -coverprofile` over its `scope` and fails
below `floor` (the aggregate) or, with `package_floor`, when any one package is
below it. A package that legitimately sits lower goes in
`package_floor_exemptions` with its own floor and a reason; a reasonless
exemption is a config error. Four more keys tune the run:

```yaml
checks:
  coverage:
    enabled: true
    tier: pre-commit
    floor: 95
    package_floor: 95
    scope: "./..."
    changed_scope: true            # pre-commit runs cover changed packages + dependents
    always_include: [./internal/guard]  # packages every scoped run also covers
    test_timeout: 30m              # passed as go test -timeout
    test_env: { LIB_PATH: "{root}/vendor/lib.so" }
```

- `changed_scope` narrows a run to the changed Go packages plus every package
  that imports one, so a one-package commit does not pay for the whole suite.
  On a scoped run the aggregate floor is deferred to the full run and the
  per-package floor still applies; with no Go change the check reports `SKIP`.
- `always_include` names packages every scoped run also covers, whatever
  changed: tests that live in one package but scan every Go file.
- `test_timeout` is passed to `go test` as `-timeout`. A package that runs past
  it is reported as a timeout naming the package, not as a failed test.
- `test_env` sets variables for the coverage run when the environment leaves
  them unset; a value the caller exports wins. `{root}` expands to the repo
  root. The names join the verdict cache key.

The narrowing follows the tier the gate **runs** at, not the tier the check is
registered at: `changed_scope` and the `race` narrowing of the `test` and
`coverage` checks apply only to a `pre-commit` run. A `pre-push` or `ci` run of
the same check covers its full scope, so a merge gate or CI checkout with no
working-tree changes still runs the whole suite.

### Tests that behave differently as root

Root ignores file permission bits, and CI gates often run as root in a
container. A test that reaches an error branch by `chmod`-ing a path away fails
there; the same test behind an `os.Geteuid() == 0` skip passes, but CI loses
the branches it covered, so a package that meets its floor locally can miss it
in CI. Two Go checks parse the unit's tracked `_test.go` files; a repo enables
one or the other:

- `root-proof-tests` fails on an `os.Chmod` to a literal mode that removes the
  owner's read or write bit, and on any comparison of `os.Geteuid()`,
  `os.Getuid()` or their `syscall` forms with 0. Its message lists inputs that
  fail for root too: a dangling symlink, a path under a regular file, a
  directory where a file is expected, or a function-variable seam.
- `chmod-root-skip` is the looser form for a repo with such tests still in
  place: it accepts an owner-locking `chmod` when the enclosing function calls
  `os.Geteuid()`.

```yaml
checks:
  root-proof-tests: { enabled: true, tier: pre-commit }
```

### Failure diagnostics

Some failures lead their output with one line that says what to do:

- **A stale Go toolchain.** When every reachable `govulncheck` finding is in
  the standard library and has a fixed release, the `vuln` check's output
  starts with `vuln — the Go toolchain is behind: <IDs> fixed in goX; set
  toolchain goX (or later) in go.mod`. Module findings, and standard-library
  findings with no fixed release, are counted apart, because a toolchain bump
  does not fix them. The check still fails.
- **A TypeScript coverage run that exited non-zero.** The output starts with
  up to three failing tests and the first error line, or, when every test
  passed and a threshold was missed, `coverage — floor not met: branches
  94.87% < 95%`.

Before a `stack: go` run, the gate compares each unit's `go env GOVERSION` with
its `go.mod` `toolchain` directive and prints one warning line when they
differ: a CI job that installs Go from `go.mod` can then reach a different test
or `govulncheck` result. The warning never fails the run, and a unit with no
`toolchain` line is not checked.

The report-only `mutation` check runs `go-mutesting` through
`scripts/go-mutesting-exec.sh` in the gated repo, and passes the unit's `tags`
to that script as `MUTEST_GO_TAGS` (empty for an untagged unit), because
`go-mutesting` cannot pass build tags itself.

## Standalone checks

Two checks also run as their own subcommands. Neither needs a `gate.yml`, so a
repo whose stack corpos-gate has no adapter for (a Godot or Rust repo, say) can
still call them from a plain pre-commit hook.

### `corpos-gate secrets`

```sh
corpos-gate secrets [--root <dir>] [--denylist <path>] [--history]
```

Scans the lines the staged diff adds for secrets (private keys and common
provider tokens) and for the terms in a denylist, one regular expression per
line, matched case-insensitively. It exits 1 on a hit and 0 otherwise. Append
`pii-allow` to a line to waive a false positive.

The denylist comes from `--denylist`, else `$CORPOS_GATE_PII_DENYLIST`, else the
repo's own `.pii-denylist`. It may be an absolute or `~/` path outside the repo.
That is what a public repo needs: the private terms it must never publish cannot
be committed into it, so they live in a file elsewhere. A missing denylist
prints a warning, and the scan checks secret patterns only.

`--history` scans every commit reachable from any ref instead of the staged
diff: each commit message and every line any commit added. Run it once before a
repo's first public push, since a clean tree can still carry a private term in
its history.

### `corpos-gate langpolicy`

```sh
corpos-gate langpolicy [--root <dir>] [--config <policy-path>] [--all]
```

Reads `.language-policy.toml` at the repo root and fails a commit that adds a
code file in a language the policy does not allow at that path. A repo with no
policy file is skipped. An edit to a file that already broke the policy is
reported as advisory and does not fail, so an existing repo can adopt the
policy before it is fully cleaned up. `--all` checks every tracked file as if
it were new: the whole-tree check that passes only once no disallowed file
remains.

```toml
schema_version = 1

[[primary]]            # one or more; no paths means the whole repo
language = "go"

[[sanctioned]]         # a secondary language the platform forces
language = "shell"
role = "ci-glue"       # split-component, notebook, or ci-glue
paths = ["scripts/**"]
reason = "hook and CI entry points"

[[frozen]]             # a sealed tree: existing files pass, new files fail
path = "legacy/**"
reason = "kept for reproducibility"

[[exception]]          # one kept file, with its justification
path = "tools/convert.py"
language = "python"
justification = "the only maintained parser for this format is in Python"
```

The language of a file comes from its extension. Config, markup and data files
are never code, and neither are JS/TS tooling configs such as
`eslint.config.js`.

## On-demand report: `corpos-gate scan`

```sh
corpos-gate scan [--repos <a,b>] [--out <dir>] [--top N] [--config <path>]
```

`scan` is not a gate tier, and nothing runs it on commit or push. It writes a
ranked report for a reviewer, so review time goes to the findings most worth
fixing. It exits 0 when the report is written, whatever the report contains,
and 1 when the scan could not run.

```sh
corpos-gate scan                       # the repos in scan.repos, report in ./scan-report/
corpos-gate scan --repos .,../other    # these repos instead
corpos-gate scan --out /tmp/r --top 100
```

For every listed repository it reports three things:

- **Duplication.** jscpd runs once over the tracked source files of all the
  repositories together, so it also finds code copied between them. Only files
  `git ls-files` lists are read; `testdata/`, `vendor/`, `node_modules/`,
  `dist/`, and the `scan.ignore` patterns are left out. Each duplicated block is
  a `warning`.
- **Findings.** The repository's own gate checks, reused: `lint`, `deadcode`,
  and `nilaway` for `stack: go`, `shell` for `stack: shell`, and one ESLint run
  for `stack: ts` that gives both the errors and the complexity scores. Each is
  an `error`, because the repository's gate would reject it.
- **Hotspots.** For each file, commits in the last `churn_months` times the
  file's highest function complexity (gocognit for Go, sonarjs cognitive
  complexity for TypeScript, 1 for any other file). A file that is both complex
  and often changed is where a fix pays off most.

Findings sort by severity, then by their file's hotspot score (a duplicated
block takes the hotter of its two files). The report keeps the top N findings
and the top N hotspots. When a source cannot run for a repository (no
`gate.yml`, a tool that failed), the report says so in a note on that
repository, so a quiet repository is not mistaken for a clean one.

The report is `scan-report.json` and `scan-report.md`, the same content for a
program and for a reader, written to `--out` or to `scan-report/` in the repo.

Configuration is an optional `scan:` block in `gate.yml`. Each repository is
named after its directory; a linked git worktree takes the name of its main
checkout, so `ignore` patterns still match when the scan runs from a worktree.

```yaml
scan:
  repos: [".", "../other"]   # relative to this gate.yml; default: this repo
  jscpd_version: 5.3.2       # required; the host jscpd must report exactly this
  gocognit_version: v1.2.1   # run via `go run`; without it Go complexity is skipped (noted)
  ignore:                    # "<repo dir name>/<glob>"; ** crosses directories
    - "other/internal/vendored/**"
  churn_months: 12           # default 12
  top: 50                    # default 50; --top overrides
```

jscpd is installed on the host rather than as a project dependency:
`npm install -g --ignore-scripts jscpd@5.3.2`. The scan checks
`jscpd --version` against the pin and stops on a mismatch.

## Diff coverage: `corpos-gate coverage`

```sh
corpos-gate coverage [--config <path>] [--base <ref>]
```

`coverage` measures what a branch changed, so an author near the floor sees the
margin and the uncovered lines in one run. It takes every change since the
merge-base with `--base` (default `main`): committed, staged, unstaged and
untracked. It scopes the run the way `changed_scope` does, to the changed
packages plus their dependents, and runs one cover profile. For each package it
prints the coverage, the floor (`package_floor`, else `floor`, with an exemption
marked `*`), the margin, and how many more statements need covering to reach the
floor. Then it lists the uncovered statements on changed lines as
`file:start-end` ranges.

It exits 0 when every affected package meets its floor and 1 when one does not
or the run failed; a usage error exits 2. It supports the `go` stack only.

## Demo

`examples/demo.sh` needs nothing but Go and the built binary. It creates
throwaway projects in a temp directory and shows corpos-gate working on each:

- a Go module, where it catches a formatting error, fails, and passes once the
  file is fixed — a real red-then-green run;
- a TypeScript project whose `package.json` carries a `jest` coverage threshold,
  where `init` infers that threshold into the starter config;
- a Python project whose `pyproject.toml` sets `fail_under`, where `init` infers
  that floor.

```sh
go build -o /tmp/corpos-gate ./cmd/corpos-gate
PATH="/tmp:$PATH" ./examples/demo.sh
```

## Packages

| Package | What it holds |
|---|---|
| `internal/gate` | The orchestrator: config parsing, the tier model, the check plan, the Go/TypeScript/Python adapters, the stack-agnostic git checks, and the declarative rule checks. |
| `internal/langpolicy` | The language-policy checker: parses `.language-policy.toml` and decides, per committed file, whether its language is allowed there. Pure, no IO. |
| `internal/gitenv` | One definition of the git-environment scrubbing every git-invoking call needs, so a command runs against the directory it names. |
| `internal/scan` | The `scan` report: runs jscpd, the repos' own lint and analysis checks, and gocognit through an injected runner, then ranks findings and hotspots and renders the JSON and Markdown report. |
| `internal/hostlock` | The exclusive host-wide file lock (flock on unix, LockFileEx on Windows) that serializes heavy gate runs, with a delayed waiting notice and a hook that lets a nested run skip its parent's lock. |
| `cmd/corpos-gate` | The CLI: `run`, `plan`, `key`, `pre-push`, `init`, `secrets`, `langpolicy`, `scan`, `coverage`, and `version`, plus the verdict cache, the `last-run.json` summary, the failure logs a `run` keeps, and the gate lock. |

## Provenance

This is a self-contained extract from a larger private agent system. The
orchestrator, the three adapters, and the CLI were lifted out as a coherent
subset and given a clean module path so the tool stands on its own. The one
change to the extracted logic is `init`, which now infers coverage thresholds
from an app's own config.
