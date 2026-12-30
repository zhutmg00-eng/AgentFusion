package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSignalsStayOnMainThread 是 app → views 数据流的静态守卫（DEV_CONVENTIONS §2.3「信号属于主线程」）：
// 控制器在 `go func(){…}` 里做网络与解码，写视图模型（c.model.*）只能经 postToMain / Post /
// postSelected 回投主线程。本测试扫描 app 包的非测试源码，凡是在 go 语句体内、且不在回投回调里
// 直接调用 c.model… 上的 Set / Get / Update（或 Model 的 Set*/Open*/Close* 方法）都算违规。
// 回投回调内部可以随意写；Peek 允许在协程里读。
func TestSignalsStayOnMainThread(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	posting := map[string]bool{"postToMain": true, "Post": true, "PostToMain": true, "postSelected": true}
	fset := token.NewFileSet()
	var bad []string
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, p, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			g, ok := n.(*ast.GoStmt)
			if !ok {
				return true
			}
			var walk func(n ast.Node)
			walk = func(n ast.Node) {
				ast.Inspect(n, func(m ast.Node) bool {
					call, ok := m.(*ast.CallExpr)
					if !ok {
						return true
					}
					name := ""
					switch fn := call.Fun.(type) {
					case *ast.SelectorExpr:
						name = fn.Sel.Name
						if posting[name] {
							return false // 回投回调在主线程执行
						}
						if touchesModel(fn.X) && writesOrTracks(name) {
							bad = append(bad, fset.Position(call.Pos()).String()+": "+name)
						}
					case *ast.Ident:
						if posting[fn.Name] {
							return false
						}
					}
					return true
				})
			}
			walk(g.Call)
			return false
		})
	}
	if len(bad) > 0 {
		t.Fatalf("协程里直接读写视图模型信号（应经 postToMain 回投主线程）:\n%s", strings.Join(bad, "\n"))
	}
}

// touchesModel 判断接收者表达式是否落在 c.model 上（c.model.X、c.model.Artifacts.Y …）。
func touchesModel(e ast.Expr) bool {
	for {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name == "model" {
				return true
			}
			e = x.X
		case *ast.CallExpr:
			e = x.Fun
		default:
			return false
		}
	}
}

func writesOrTracks(name string) bool {
	switch name {
	case "Set", "Get", "Update":
		return true
	}
	for _, p := range []string{"Set", "Open", "Close", "Select", "Append", "Seal", "Abort", "Clear", "Fill", "Dismiss", "Jump", "Forget", "Toggle"} {
		if strings.HasPrefix(name, p) && len(name) > len(p) {
			return true
		}
	}
	return false
}
