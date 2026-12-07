package main

// Gate verdict cache.
//
// One change is often gated four times on the same tree: a manual run, the
// commit hook, the merge gate, and a re-land. A green run therefore writes a
// pass record keyed on everything that decides its verdict, and a later run
// with the same key prints "cached PASS" and exits 0 without running a check.
//
// The key covers:
//   - the working tree, untracked files included (a temp-index `git add -A`
//     then `git write-tree`), because the checks read files on disk;
//   - the real index tree and the HEAD tree, because the secrets check scans
//     the staged diff and pre-commit coverage scopes to packages changed
//     against HEAD;
//   - the gate.yml bytes, the gate binary (stamps normalized, see binaryID),
//     the tier, and the --skip set;
//   - the values of the env vars custom checks declare as inputs (`env:`),
//     so an env change is a new input, not a flake.
//
// Failures are never cached. CI never reads or writes the cache. A record
// expires after passTTL, which bounds how long an input outside the tree (a
// sibling checkout a drift check reads, the vuln database) can be masked.

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sophdn/corpos-gate/internal/gate"
)

// passTTL is how long a pass record satisfies a later run.
const passTTL = 12 * time.Hour

// verdictInputs are the components a cache key hashes. Each is recorded in
// the pass record so a reader can see why two runs did or did not match.
type verdictInputs struct {
	Tree      string `json:"tree"`
	IndexTree string `json:"index_tree"`
	HeadTree  string `json:"head_tree"`
	ConfigSHA string `json:"config_sha"`
	BinaryID  string `json:"binary_id"`
	Skip      string `json:"skip"`
	// Env is the declared env inputs (custom `env:`), see envInputs.
	Env string `json:"env,omitempty"`
}

// key hashes the inputs with a tier into the cache key. Env joins the hash
// only when a check declares one, so the keys of configs without env inputs
// are unchanged.
func (in verdictInputs) key(tier gate.Tier) string {
	h := sha256.New()
	fmt.Fprintf(h, "tree=%s\nindex=%s\nhead=%s\nconfig=%s\nbinary=%s\nskip=%s\ntier=%s\n",
		in.Tree, in.IndexTree, in.HeadTree, in.ConfigSHA, in.BinaryID, in.Skip, tier)
	if in.Env != "" {
		fmt.Fprintf(h, "env=%s\n", in.Env)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// envInputs renders the declared env inputs for the key: "NAME=<digest>" for
// a set variable (12 hex chars of its value's SHA-256, so a secret never lands
// in a pass record) or "NAME unset", comma-joined in the order given. Set-but-
// empty and unset differ. No names give "".
func envInputs(names []string, lookup func(string) (string, bool)) string {
	parts := make([]string, 0, len(names))
	for _, name := range names {
		v, ok := lookup(name)
		if !ok {
			parts = append(parts, name+" unset")
			continue
		}
		sum := sha256.Sum256([]byte(v))
		parts = append(parts, name+"="+hex.EncodeToString(sum[:])[:12])
	}
	return strings.Join(parts, ",")
}

// passRecord is one cached green run.
type passRecord struct {
	Key      string        `json:"key"`
	Tier     string        `json:"tier"`
	PassedAt time.Time     `json:"passed_at"`
	Version  string        `json:"corpos_gate_version"`
	Inputs   verdictInputs `json:"inputs"`
	Checks   []string      `json:"checks"`
}

// gateRepo is the git context of one gate run: where the per-worktree state
// (last-run summary, failure logs) and the shared pass cache live.
type gateRepo struct {
	top       string // working-tree root
	gitDir    string // this worktree's git dir (.git, or .git/worktrees/<name>)
	commonDir string // the repository's shared git dir
}

// stateDir is this worktree's corpos-gate dir. It is keyed on the per-worktree
// git dir, never the common dir, so two worktrees' summaries and failure logs
// cannot mix.
func (g *gateRepo) stateDir() string { return filepath.Join(g.gitDir, "corpos-gate") }

// passDir holds the pass records. It is shared by every worktree: a record is
// keyed on the full tree, so the merge gate in the integration worktree can
// reuse a pass from the branch's worktree when the trees are identical.
func (g *gateRepo) passDir() string { return filepath.Join(g.commonDir, "corpos-gate", "passes") }

// resolveGateRepo finds the git context for dir. It returns nil when dir is
// not inside a git working tree; the cache and summary are then off.
func resolveGateRepo(dir string) *gateRepo {
	out, err := gitIn(dir, nil, "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		return nil
	}
	return &gateRepo{top: lines[0], gitDir: lines[1], commonDir: lines[2]}
}

// gitIn runs git in dir with extra environment entries and returns stdout.
func gitIn(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// inputs computes the verdict inputs for the current state of the tree and
// the current values of the declared env inputs envNames.
func (g *gateRepo) inputs(configPath string, skip, envNames []string) (verdictInputs, error) {
	var in verdictInputs
	var err error
	if in.Tree, err = g.workingTree(); err != nil {
		return in, err
	}
	if in.IndexTree, err = gitIn(g.top, nil, "write-tree"); err != nil {
		return in, err
	}
	in.IndexTree = strings.TrimSpace(in.IndexTree)
	in.HeadTree = "unborn"
	if out, herr := gitIn(g.top, nil, "rev-parse", "--verify", "--quiet", "HEAD^{tree}"); herr == nil {
		in.HeadTree = strings.TrimSpace(out)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return in, err
	}
	sum := sha256.Sum256(raw)
	in.ConfigSHA = hex.EncodeToString(sum[:])
	if in.BinaryID, err = binaryID(); err != nil {
		return in, err
	}
	sorted := append([]string(nil), skip...)
	sort.Strings(sorted)
	in.Skip = strings.Join(sorted, ",")
	in.Env = envInputs(envNames, os.LookupEnv)
	return in, nil
}

// workingTree returns the tree object of the working tree as the checks see
// it: tracked files at their on-disk content plus untracked, non-ignored
// files. It stages into a COPY of the index, so the real index is untouched.
func (g *gateRepo) workingTree() (string, error) {
	indexPath, err := gitIn(g.top, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp("", "corpos-gate-index-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpPath := filepath.Join(tmpDir, "index")
	// A missing index (a fresh repo) stays missing in the copy: git accepts a
	// missing index file but not an empty one.
	// The copy keeps the real index's mtime: git spots a same-size edit made in
	// the same second as the last index write only by comparing entry mtimes
	// with the index file's own mtime, and a fresh mtime would hide it.
	realIndex := strings.TrimSpace(indexPath)
	raw, err := os.ReadFile(realIndex)
	switch {
	case err == nil:
		err = copyIndex(realIndex, tmpPath, raw)
	case errors.Is(err, os.ErrNotExist):
		err = nil
	}
	if err != nil {
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + tmpPath}
	if _, err := gitIn(g.top, env, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	out, err := gitIn(g.top, env, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// binaryID identifies the running gate binary by content. A plain file hash
// would change on every build when the build stamps the HEAD SHA and the
// build time into the binary with -ldflags -X (and the Go build ID hashes
// those flags), so the cache would never hit across a commit. The hash
// therefore blanks the two stamp values and the ELF build-ID notes first: two
// builds of the same source then hash alike, and any real code change still
// differs. Build with -trimpath -buildvcs=false as well, so the worktree path
// and VCS state do not leak into the bytes either.
func binaryID() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return binaryIDOf(exe)
}

// binaryIDOf is binaryID for the binary at path.
func binaryIDOf(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return normalizedBinaryHash(raw, gitSHA, builtAtUnix), nil
}

// normalizedBinaryHash is binaryID's pure core.
func normalizedBinaryHash(raw []byte, stamps ...string) string {
	b := append([]byte(nil), raw...)
	if f, err := elf.NewFile(bytes.NewReader(b)); err == nil {
		for _, s := range f.Sections {
			if s.Type == elf.SHT_NOTE && strings.Contains(s.Name, "build") && s.Offset+s.Size <= uint64(len(b)) {
				clear(b[s.Offset : s.Offset+s.Size])
			}
		}
	}
	for _, s := range stamps {
		// The defaults ("unversioned", "0") are not stamps; blanking a
		// short common string would only blur the hash.
		if len(s) < 6 || s == "unversioned" {
			continue
		}
		b = bytes.ReplaceAll(b, []byte(s), make([]byte, len(s)))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// lookupPass returns a live pass record that satisfies a run at tier: one
// recorded at tier or at any wider tier (tiers are a superset), not older
// than passTTL. A stale record found on the way is deleted.
func (g *gateRepo) lookupPass(in verdictInputs, tier gate.Tier, now time.Time) *passRecord {
	for t := tier; t <= gate.TierCI; t++ {
		path := filepath.Join(g.passDir(), in.key(t)+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec passRecord
		if json.Unmarshal(raw, &rec) != nil || now.Sub(rec.PassedAt) > passTTL {
			_ = os.Remove(path)
			continue
		}
		return &rec
	}
	return nil
}

// storePass writes the pass record for a green run.
func (g *gateRepo) storePass(in verdictInputs, tier gate.Tier, planned []gate.PlanEntry, now time.Time) error {
	rec := passRecord{
		Key:      in.key(tier),
		Tier:     tier.String(),
		PassedAt: now.UTC(),
		Version:  strings.TrimSpace(versionLine()),
		Inputs:   in,
	}
	for _, e := range planned {
		rec.Checks = append(rec.Checks, e.Name)
	}
	return writeJSONAtomic(filepath.Join(g.passDir(), rec.Key+".json"), rec)
}

// prunePasses deletes pass records older than passTTL.
func (g *gateRepo) prunePasses(now time.Time) {
	pruneOlder(g.passDir(), ".json", passTTL, now)
}

// pruneOlder deletes the files in dir with the given suffix whose mtime is
// older than age.
func pruneOlder(dir, suffix string, age time.Duration, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		info, err := e.Info()
		if err == nil && now.Sub(info.ModTime()) > age {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// writeJSONAtomic writes v as indented JSON via a temp file and a rename, so a
// concurrent reader never sees a half-written file.
func writeJSONAtomic[T passRecord | lastRun](path string, v T) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(raw, '\n'))
}

// writeFileAtomic writes data to path via a temp file in the same dir.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ciEnvironment reports whether the gate runs under CI, where it always runs
// in full: CI is the backstop the cache relies on.
func ciEnvironment() bool {
	v := strings.TrimSpace(os.Getenv("CI"))
	return v != "" && v != "false" && v != "0"
}

// copyIndex writes raw (the bytes of the index at src) to dst and gives dst
// the mtime of src.
func copyIndex(src, dst string, raw []byte) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}
