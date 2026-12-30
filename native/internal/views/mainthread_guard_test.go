package views

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSignalsStayOnMainThread 是视图包里后台协程的静态守卫（DEV_CONVENTIONS §2.3「信号属于主线程」）：
// 视图只在缩略图 / 摘要这类按需回填里起协程，读完数据必须经 Actions.post（ui.Context.Post）回到主线程
// 再写 Model。凡是在 go 语句体内、且不在回投回调里直接调用 m… 上的 Set / Get / Update 或
// Set*/Open*/Close* 等写方法都算违规。与 app 包的同名测试是一对。
func TestSignalsStayOnMainThread(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	posting := map[string]bool{"post": true, "Post": true}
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
		t.Fatalf("协程里直接读写视图模型信号（应经 Actions.post 回投主线程）:\n%s", strings.Join(bad, "\n"))
	}
}

// touchesModel 判断接收者表达式是否以视图模型参数 m 为根（m.X、m.Artifacts.Y …）。
func touchesModel(e ast.Expr) bool {
	for {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			e = x.X
		case *ast.CallExpr:
			e = x.Fun
		case *ast.Ident:
			return x.Name == "m"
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
