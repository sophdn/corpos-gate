// Package scan builds the on-demand optimization report behind `corpos-gate
// scan`: copy-paste across every listed repository (jscpd), each
// repository's own lint and analysis findings (reusing its gate checks), and
// a hotspot score per file (commits over a window × the file's highest
// function complexity). Findings are ranked by severity, then hotspot score.
//
// ## Intended use
//
// **Workflow served:** a reviewer wants the few changes most worth making
// across the listed repositories, not a raw dump of every tool's output. The
// scan sweeps deterministically and ranks, so review time goes to the top of
// the list.
//
// **Invocation pattern:** `rep, err := scan.Run(ctx, deps, opts)` then
// `scan.WriteReports(rep, outDir, write)`. `deps scan.Deps` injects the
// command Runner, file reader, gate.yml loader, and clock, so the whole
// pipeline runs against fakes in tests. The CLI (`corpos-gate scan`) builds
// Options from gate.yml's scan block.
//
// **Success shape:** a Report with per-repo summaries (including notes for
// any source that could not run), total and cross-repo clone counts, and the
// top-N findings and hotspots; written as scan-report.json and
// scan-report.md. Run returns an error only when the scan as a whole cannot
// proceed (no repos, jscpd unpinned or the wrong version, git failing).
//
// **Non-goals:** not a gate tier and never blocks a commit; does not fix
// anything; does not convert to SARIF (its JSON is the one format); does not
// install tools (jscpd is host-installed and version-checked).
package scan
