package gate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// toolchainRepo makes a repo root whose go/go.mod carries goMod.
func toolchainRepo(t *testing.T, goMod string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go", "go.mod"), []byte(goMod), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

const pinnedGoMod = "module example\n\ngo 1.26.4\n\ntoolchain go1.26.9\n"

func TestGoToolchainWarnings(t *testing.T) {
	goCfg := &Config{Stack: "go", Units: []Unit{{Dir: "go"}}}
	cases := []struct {
		name  string
		goMod string
		reply reply
		want  string // "" = no warning
	}{
		{"mismatch", pinnedGoMod, reply{out: "go1.26.6\n"}, "local Go toolchain go1.26.6 differs from the go.mod toolchain go1.26.9 (go/go.mod)"},
		{"match", pinnedGoMod, reply{out: "go1.26.9\n"}, ""},
		{"no toolchain line", "module example\n\ngo 1.26.4\n", reply{out: "go1.26.6\n"}, ""},
		{"empty toolchain line", "module example\ntoolchain \n", reply{out: "go1.26.6\n"}, ""},
		{"go env cannot run", pinnedGoMod, reply{err: errors.New("no go")}, ""},
		{"go env fails", pinnedGoMod, reply{out: "x", code: 1}, ""},
		{"go env empty", pinnedGoMod, reply{out: "  \n"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fr := replying(c.reply.out, c.reply.code, c.reply.err)
			got := goToolchainWarnings(context.Background(), goCfg, fr.env(toolchainRepo(t, c.goMod)))
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("want no warning, got %v", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], c.want) || !strings.HasPrefix(got[0], "[corpos-gate] warning:") {
				t.Fatalf("got %v, want one line containing %q", got, c.want)
			}
		})
	}

	t.Run("no go.mod runs nothing", func(t *testing.T) {
		fr := replying("go1.26.6", 0, nil)
		if got := goToolchainWarnings(context.Background(), goCfg, fr.env(t.TempDir())); len(got) != 0 || len(fr.calls) != 0 {
			t.Fatalf("got %v, calls %v", got, fr.calls)
		}
	})
	t.Run("non-go stack", func(t *testing.T) {
		fr := replying("go1.26.6", 0, nil)
		if got := goToolchainWarnings(context.Background(), &Config{Stack: "ts", Units: []Unit{{Dir: "go"}}}, fr.env(toolchainRepo(t, pinnedGoMod))); got != nil {
			t.Fatalf("got %v", got)
		}
	})
}

// Run prints the warning once, before the checks.
func TestRunPrintsToolchainWarning(t *testing.T) {
	cfg := &Config{Stack: "go", Units: []Unit{{Dir: "go"}}, Checks: map[string]CheckConfig{}}
	fr := replying("go1.27.0\n", 0, nil)
	env := fr.env(toolchainRepo(t, pinnedGoMod))
	var out bytes.Buffer
	env.Out = &out
	if _, ok, err := Run(context.Background(), cfg, TierPreCommit, env, nil); err != nil || !ok {
		t.Fatalf("Run: ok=%v err=%v", ok, err)
	}
	if n := strings.Count(out.String(), "warning: local Go toolchain go1.27.0 differs"); n != 1 {
		t.Fatalf("want one warning line, got %d:\n%s", n, out.String())
	}
}
