package gate

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
)

// changedGoPackages maps the repo's currently-changed Go files to the set
// of `./`-relative package import patterns under a unit, deduped and
// sorted. It runs `git diff --name-only HEAD` (unstaged + committed drift
// vs HEAD) and `git diff --name-only --cached` (staged) in the repo root,
// keeps the `*.go` paths that fall under unit.Dir, and collapses each to
// its package directory as a `./…` pattern (the unit root maps to ".").
//
// It is used to SCOPE a pre-commit race run to only what changed, so the
// data-race detector (which roughly doubles suite runtime) stays off the
// hot pre-commit path for the whole tree. An empty result means nothing
// Go changed → the caller SKIPs the race run.
//
// All IO flows through env.runner(), so the mapping is hermetically
// testable with a fake Runner (fake `git diff` output → expected package
// set) — this is why it takes (ctx, env, unit) rather than bare path
// strings.
func changedGoPackages(ctx context.Context, env RunEnv, unit Unit) ([]string, error) {
	run := env.runner()
	var files []string
	for _, args := range [][]string{
		{"diff", "--name-only", "HEAD"},
		{"diff", "--name-only", "--cached"},
	} {
		out, _, err := run(ctx, env.RepoRoot, "git", args...)
		if err != nil {
			return nil, err
		}
		files = append(files, splitLines(out)...)
	}

	return goPackagePatterns(files, unit), nil
}

// goPackagePatterns collapses repo-root-relative file paths to the sorted,
// deduped `./…` package patterns of the *.go files under unit.Dir (the unit
// root maps to "."). Shared by changedGoPackages (changes vs HEAD) and the
// diff-coverage report (changes vs a base branch).
func goPackagePatterns(files []string, unit Unit) []string {
	// Prefix that a repo-root-relative path must carry to belong to this
	// unit. A "." (or empty) unit dir spans the whole repo, so no prefix.
	prefix := unitPrefix(unit)

	seen := map[string]bool{}
	for _, f := range files {
		f = strings.TrimSpace(f)
		if !strings.HasSuffix(f, ".go") {
			continue
		}
		rel := f
		if prefix != "" {
			if !strings.HasPrefix(f, prefix) {
				continue
			}
			rel = strings.TrimPrefix(f, prefix)
		}
		dir := filepath.Dir(rel)
		pat := "."
		if dir != "." && dir != "" {
			pat = "./" + dir
		}
		seen[pat] = true
	}

	pkgs := make([]string, 0, len(seen))
	for p := range seen {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	return pkgs
}

// unitPrefix is the "dir/" prefix a repo-root-relative path carries when it
// belongs to unit, or "" for a unit rooted at the repo root.
func unitPrefix(unit Unit) string {
	if unit.Dir != "." && unit.Dir != "" {
		return strings.TrimSuffix(unit.Dir, "/") + "/"
	}
	return ""
}

// affectedGoPackages returns the import paths of the changed Go packages PLUS
// every package in the module that transitively imports one of them (its
// dependents). It is the scope for a changed-package coverage run: building on
// changedGoPackages for the changed set, resolving those patterns to import
// paths, and inverting the `go list` dependency graph to add dependents. An
// empty result — nothing Go changed, or no changed pattern resolves to a live
// package — tells the caller to SKIP.
//
// Dependents are included because a change to a library package can break a
// package that imports it; a scope of only the directly-changed package would
// let that break through the per-commit gate and surface only at the full
// pre-push run. Resolution follows non-test imports (.Deps): a package whose
// TEST files import the changed package but whose non-test code does not is not
// caught here — the full pre-push run still covers it.
//
// All IO flows through env.runner(), so the inversion is hermetically testable
// with fake git + `go list` output.
func affectedGoPackages(ctx context.Context, env RunEnv, unit Unit) ([]string, error) {
	changedPatterns, err := changedGoPackages(ctx, env, unit)
	if err != nil {
		return nil, err
	}
	affected, _, err := affectedFromPatterns(ctx, env, unit, changedPatterns)
	return affected, err
}

// affectedFromPatterns resolves changed `./…` package patterns to import paths
// and returns every live module package that IS one of them or transitively
// imports one (sorted), plus the resolved changed set itself. Both are empty
// when nothing resolves.
func affectedFromPatterns(ctx context.Context, env RunEnv, unit Unit, changedPatterns []string) ([]string, map[string]bool, error) {
	if len(changedPatterns) == 0 {
		return nil, nil, nil
	}
	run := env.runner()
	dir := unitDir(env, unit)

	// Resolve the changed ./… patterns to import paths. -e tolerates a pattern
	// whose package the change deleted (no tests to run; its dependents fail
	// the build check instead), which the loop then skips: a `go list -e` line
	// for an unresolvable pattern is not a bare import path.
	resolveArgs := append([]string{"list"}, goTagArgs(unit.Tags, append([]string{"-e"}, changedPatterns...)...)...)
	cOut, _, err := run(ctx, dir, "go", resolveArgs...)
	if err != nil {
		return nil, nil, err
	}
	changed := map[string]bool{}
	for _, p := range splitLines(cOut) {
		if p != "" && !strings.ContainsAny(p, " \t") {
			changed[p] = true
		}
	}
	if len(changed) == 0 {
		return nil, nil, nil
	}

	// Invert the dependency graph: list every package with its transitive
	// deps, and keep the package when it IS changed or DEPENDS ON a changed
	// package. One line per package: "<import-path>\t<dep> <dep> …".
	depArgs := append([]string{"list"}, goTagArgs(unit.Tags, "-f", "{{.ImportPath}}\t{{join .Deps \" \"}}", "./...")...)
	depOut, _, err := run(ctx, dir, "go", depArgs...)
	if err != nil {
		return nil, nil, err
	}
	// affected is sourced ONLY from the ./... listing, so a changed package the
	// change DELETED (present in `changed` from `go list -e`, absent from the
	// live module listing) is correctly excluded — it has no tests to run, and
	// the build check catches its orphaned dependents.
	affected := map[string]bool{}
	for _, line := range splitLines(depOut) {
		path, depsField, _ := strings.Cut(line, "\t")
		if path == "" {
			continue
		}
		if changed[path] {
			affected[path] = true
			continue
		}
		for _, dep := range strings.Fields(depsField) {
			if changed[dep] {
				affected[path] = true
				break
			}
		}
	}

	out := make([]string, 0, len(affected))
	for p := range affected {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, changed, nil
}

// splitLines splits git output into non-empty trimmed lines.
func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}
