package gate

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// rootProofHint is the fix the root-proof-tests check points to.
const rootProofHint = `Root ignores file permission bits, and the CI gate runs as root. A test that reaches an error branch by chmod-ing a path away fails there, and the same test behind an os.Geteuid() root skip passes but leaves those branches uncovered, so a package at the per-package coverage floor locally falls under it in CI. Reach the error with an input that fails for root too:

	a dangling symlink (os.Symlink to a missing target): open and stat fail
	a path under a regular file: ENOTDIR
	a directory where a file is expected: EISDIR on write
	a root path that is not a valid glob pattern ("[")

or inject the failure through a function-variable seam (var removeAll = os.RemoveAll).`

// runRootProofTests fails when a test file under the unit does something that
// behaves differently as root: an os.Chmod to a literal mode that removes the
// owner's read or write bit, or a comparison of the user id with 0. It is the
// stricter successor to chmod-root-skip, which accepts a root skip; a repo
// enables one or the other.
func runRootProofTests(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit) (res Result) {
	defer res.begin(name, tier)()
	hits, err := unitTestFileHits(ctx, env, unit, rootDependentTestCode)
	if err != nil {
		res.Err = err
		return res
	}
	if len(hits) == 0 {
		res.OK = true
		return res
	}
	res.Output = fmt.Sprintf("%d test line(s) that behave differently as root:\n%s\n\n%s", len(hits), strings.Join(hits, "\n"), rootProofHint)
	return res
}

// unitTestFileHits applies scan to every tracked _test.go file under the unit
// and collects the hits. A tracked file that cannot be read (staged, then
// deleted) has nothing to check.
func unitTestFileHits(ctx context.Context, env RunEnv, unit Unit, scan func(name string, src []byte) []string) ([]string, error) {
	files, err := ruleFiles(ctx, env, "", nil)
	if err != nil {
		return nil, err
	}
	dir := path.Clean(filepath.ToSlash(unit.Dir))
	var hits []string
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") || (dir != "." && !strings.HasPrefix(f, dir+"/")) {
			continue
		}
		src, rerr := os.ReadFile(filepath.Join(env.RepoRoot, f))
		if rerr != nil {
			continue
		}
		hits = append(hits, scan(f, src)...)
	}
	return hits, nil
}

// rootDependentTestCode returns "file:line: ..." for each os.Chmod in src to a
// literal mode that removes the owner's read or write bit, and each
// comparison of os.Geteuid(), os.Getuid() or their syscall forms with 0. A
// file that does not parse is left to the compiler.
func rootDependentTestCode(name string, src []byte) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil
	}
	var hits []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			if mode, ok := ownerLockingChmod(e); ok {
				hits = append(hits, fmt.Sprintf("%s:%d: os.Chmod to %#o (root ignores permission bits)", name, fset.Position(e.Pos()).Line, mode))
			}
		case *ast.BinaryExpr:
			if fn, ok := rootComparison(e); ok {
				hits = append(hits, fmt.Sprintf("%s:%d: %s compared with 0 (the test branches on root)", name, fset.Position(e.Pos()).Line, fn))
			}
		}
		return true
	})
	return hits
}

// ownerLockingChmod reports whether call is os.Chmod to a literal mode that
// removes the owner's read or write bit, and the mode.
func ownerLockingChmod(call *ast.CallExpr) (int64, bool) {
	if !isOSCall(call, "Chmod") || len(call.Args) != 2 {
		return 0, false
	}
	mode, ok := literalMode(call.Args[1])
	if !ok || (mode>>6)&0o6 == 0o6 {
		return 0, false
	}
	return mode, true
}

// rootComparison reports whether e compares a user-id call with the literal 0
// (==, !=), and names the call.
func rootComparison(e *ast.BinaryExpr) (string, bool) {
	if e.Op != token.EQL && e.Op != token.NEQ {
		return "", false
	}
	for _, pair := range [2][2]ast.Expr{{e.X, e.Y}, {e.Y, e.X}} {
		fn, ok := uidCall(pair[0])
		if !ok {
			continue
		}
		if lit, ok := pair[1].(*ast.BasicLit); ok && lit.Kind == token.INT && lit.Value == "0" {
			return fn, true
		}
	}
	return "", false
}

// uidCall reports whether e is os.Geteuid(), os.Getuid() or the syscall form,
// and names it.
func uidCall(e ast.Expr) (string, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Geteuid" && sel.Sel.Name != "Getuid") {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || (pkg.Name != "os" && pkg.Name != "syscall") {
		return "", false
	}
	return pkg.Name + "." + sel.Sel.Name + "()", true
}
