package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// goToolchainWarnings returns one warning line per Go unit whose running
// toolchain (`go env GOVERSION` in the unit dir) differs from the go.mod
// `toolchain` directive. CI installs Go from go.mod (setup-go go-version-file),
// so a local gate on another patch release can pass while CI fails govulncheck
// on a stdlib CVE, or the reverse. It is a
// warning, never a failure: GOTOOLCHAIN=auto already switches to the pinned
// release when the local one is older, so a mismatch means GOTOOLCHAIN=local or
// a newer local Go, both legitimate.
//
// A unit with no go.mod, no toolchain directive, or a `go env` that cannot run
// produces no line: the check has nothing to compare, and the real checks will
// report a broken toolchain on their own.
func goToolchainWarnings(ctx context.Context, cfg *Config, env RunEnv) []string {
	if cfg.Stack != "go" {
		return nil
	}
	var out []string
	for _, unit := range cfg.Units {
		dir := unitDir(env, unit)
		pinned := goModToolchain(filepath.Join(dir, "go.mod"))
		if pinned == "" {
			continue
		}
		got, code, err := env.runner()(ctx, dir, "go", "env", "GOVERSION")
		if err != nil || code != 0 {
			continue
		}
		fields := strings.Fields(got)
		if len(fields) == 0 {
			continue
		}
		if local := fields[0]; local != pinned {
			out = append(out, fmt.Sprintf(
				"[corpos-gate] warning: local Go toolchain %s differs from the go.mod toolchain %s (%s); CI uses %s, so test and govulncheck results can differ",
				local, pinned, filepath.Join(unit.Dir, "go.mod"), pinned))
		}
	}
	return out
}

// goModToolchain returns the version named by a go.mod `toolchain` directive
// (e.g. "go1.26.9"), or "" when the file or the directive is absent.
func goModToolchain(goMod string) string {
	raw, err := os.ReadFile(goMod)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "toolchain "); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				return f[0]
			}
		}
	}
	return ""
}
