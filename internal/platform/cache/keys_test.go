package cache

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"golang.org/x/tools/go/packages"
)

func TestKeyBuilders(t *testing.T) {
	id := uuid.MustParse("01926f3e-1234-7abc-8def-123456789012")
	k := ForStore(id)
	assert.Equal(t, "s:01926f3e-1234-7abc-8def-123456789012:product:42", k.Key("product", "42"))
	assert.Equal(t, "s:01926f3e-1234-7abc-8def-123456789012:epoch", k.EpochKey())
	assert.Equal(t, "g:host:shop.example.com", GlobalKey("host", "shop.example.com"))
}

// TestKeysAreNamespaced is the cache-key lint (specs 02 §9): any go-redis call
// whose key is a string literal (or a fmt.Sprintf format / concatenation starting
// with a literal) must start with "s:" or "g:". Keys built with ForStore and
// GlobalKey pass by construction.
func TestKeysAreNamespaced(t *testing.T) {
	if testing.Short() {
		t.Skip("loads and type-checks the whole module")
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  filepath.Join("..", "..", ".."),
	}
	pkgs, err := packages.Load(cfg, "./cmd/...", "./internal/...")
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		for _, e := range pkg.Errors {
			t.Fatalf("load %s: %v", pkg.PkgPath, e)
		}
		for _, f := range pkg.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) < 2 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !isRedisMethod(pkg.TypesInfo, sel) {
					return true
				}
				if key, ok := literalKey(call.Args[1]); ok && !strings.HasPrefix(key, "s:") && !strings.HasPrefix(key, "g:") {
					t.Errorf("un-namespaced cache key (use cache.ForStore or cache.GlobalKey): %s: %q",
						pkg.Fset.Position(call.Pos()), key)
				}
				return true
			})
		}
	}
}

// isRedisMethod reports whether sel is a method call on a go-redis client or pipeline.
func isRedisMethod(info *types.Info, sel *ast.SelectorExpr) bool {
	s, ok := info.Selections[sel]
	if !ok || s.Kind() != types.MethodVal {
		return false
	}
	fn, ok := s.Obj().(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "github.com/redis/go-redis/v9"
}

// literalKey extracts a string literal key, including the format of fmt.Sprintf
// and the left-most literal of a string concatenation.
func literalKey(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			return literalKey(v.X)
		}
	case *ast.CallExpr:
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(v.Args) > 0 {
			return literalKey(v.Args[0])
		}
	}
	return "", false
}
