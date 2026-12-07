package main

// `corpos-gate key` prints the verdict-cache key, so a wrapper
// (a repo's own pre-commit script) can remember its own pass for exactly the inputs the
// gate's cache keys on.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func keyIn(t *testing.T, cfg string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := runCLI(append([]string{"key", "--config", cfg}, args...), &out, &errb)
	return code, strings.TrimSpace(out.String()), errb.String()
}

func TestKeyMatchesRunCacheKey(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	cfg := filepath.Join(r.dir, "gate.yml")
	code, k1, errs := keyIn(t, cfg, "--tier=pre-push")
	if code != 0 || len(k1) != 64 {
		t.Fatalf("key: code %d key %q stderr %s", code, k1, errs)
	}
	// Stable on an unchanged tree.
	if _, k2, _ := keyIn(t, cfg, "--tier=pre-push"); k2 != k1 {
		t.Fatalf("key changed on an unchanged tree: %s vs %s", k1, k2)
	}
	// It is the key `run` stores its pass record under.
	if code, out := r.run("--tier=pre-push"); code != 0 {
		t.Fatalf("run: %d\n%s", code, out)
	}
	repo := mustGateRepo(t, r.dir)
	if m, _ := filepath.Glob(filepath.Join(repo.passDir(), k1+".json")); len(m) != 1 {
		t.Fatalf("no pass record under the printed key %s in %s", k1, repo.passDir())
	}
	// Tier, skip set and tree all change it.
	if _, k, _ := keyIn(t, cfg, "--tier=pre-commit"); k == k1 {
		t.Fatal("tier must change the key")
	}
	if _, k, _ := keyIn(t, cfg, "--tier=pre-push", "--skip=push-only"); k == k1 {
		t.Fatal("skip set must change the key")
	}
	r.write("tracked.txt", "changed\n")
	if _, k, _ := keyIn(t, cfg, "--tier=pre-push"); k == k1 {
		t.Fatal("a tree edit must change the key")
	}
}

func TestKeyErrors(t *testing.T) {
	r := newGitRepo(t, countingChecks)
	cfg := filepath.Join(r.dir, "gate.yml")
	if code, _, _ := keyIn(t, cfg, "--tier=nope"); code != 2 {
		t.Fatalf("bad tier: code %d, want 2", code)
	}
	if code, _, _ := keyIn(t, cfg, "--bogus"); code != 2 {
		t.Fatalf("bad flag: code %d, want 2", code)
	}
	if code, _, _ := keyIn(t, cfg, "--tier=pre-push", "--only=nope"); code == 0 {
		t.Fatal("an --only name outside the plan must fail")
	}
	// No git repo: no key, exit 1.
	dir := t.TempDir()
	plain := filepath.Join(dir, "gate.yml")
	body := "stack: shell\nunits:\n  - dir: .\ncustom:\n" + strings.ReplaceAll(countingChecks, "@S", dir)
	if err := os.WriteFile(plain, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := keyIn(t, plain, "--tier=pre-push"); code != 1 || out != "" || !strings.Contains(errs, "no verdict key") {
		t.Fatalf("outside git: code %d out %q err %q", code, out, errs)
	}
}
