package gate

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

// chmodRootSkipHint is the fix the chmod-root-skip check points to.
const chmodRootSkipHint = `A test that removes the owner's read or write permission passes as a normal user and fails under root, which ignores those bits (the CI gate runs as root in its container). Either skip the test under root:

	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}

or inject the failure through a function-variable seam (var osX = os.X) instead of chmod.`

// runChmodRootSkip fails when a test file under the unit chmods a path to a
// mode that removes the owner's read or write bit, unless a function
// enclosing the call checks os.Geteuid().
func runChmodRootSkip(ctx context.Context, env RunEnv, name string, tier Tier, unit Unit) (res Result) {
	defer res.begin(name, tier)()
	hits, err := unitTestFileHits(ctx, env, unit, chmodWithoutRootSkip)
	if err != nil {
		res.Err = err
		return res
	}
	if len(hits) == 0 {
		res.OK = true
		return res
	}
	res.Output = fmt.Sprintf("%d permission test(s) without a root skip:\n%s\n\n%s", len(hits), strings.Join(hits, "\n"), chmodRootSkipHint)
	return res
}

// chmodWithoutRootSkip returns "file:line: ..." for each os.Chmod call in src
// whose literal mode removes the owner's read or write bit and that no
// enclosing function guards with a direct os.Geteuid() call. A file that does
// not parse is left to the compiler.
func chmodWithoutRootSkip(name string, src []byte) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil
	}
	guarded := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if body := funcBody(n); body != nil {
			guarded[n] = callsGeteuid(body)
		}
		return true
	})

	var hits []string
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		mode, ok := ownerLockingChmod(call)
		if !ok {
			return true
		}
		for _, s := range stack {
			if guarded[s] {
				return true
			}
		}
		hits = append(hits, fmt.Sprintf("%s:%d: os.Chmod to %#o with no os.Geteuid() root skip", name, fset.Position(call.Pos()).Line, mode))
		return true
	})
	return hits
}

// funcBody is the body of a function declaration or literal, else nil.
func funcBody(n ast.Node) *ast.BlockStmt {
	switch f := n.(type) {
	case *ast.FuncDecl:
		return f.Body
	case *ast.FuncLit:
		return f.Body
	}
	return nil
}

// callsGeteuid reports whether body calls os.Geteuid() itself, not inside a
// nested function literal (a guard in a sibling closure protects nothing).
func callsGeteuid(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested || found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && isOSCall(call, "Geteuid") {
			found = true
		}
		return true
	})
	return found
}

// isOSCall reports whether call is os.<fn>(...).
func isOSCall(call *ast.CallExpr, fn string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != fn {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "os"
}

// literalMode is the value of an integer literal file mode, in any base Go
// accepts (0o000, 0000, 0). A computed mode is not checked.
func literalMode(e ast.Expr) (int64, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.ReplaceAll(lit.Value, "_", ""), 0, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
