package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// TestAllChannelDiffersInjectCache 验证 cmd/mytgfs 中构造的 TelegramChannelDiffer 均注入了 ChannelCache。
func TestAllChannelDiffersInjectCache(t *testing.T) {
	files := []string{"shell_cmds.go", "sync_cmd.go", "web_cmd.go"}
	fset := token.NewFileSet()
	found := 0
	for _, name := range files {
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := cl.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "TelegramChannelDiffer" {
				return true
			}
			found++
			hasCache := false
			for _, elt := range cl.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Cache" {
						hasCache = true
					}
				}
			}
			if !hasCache {
				pos := fset.Position(cl.Pos())
				t.Errorf("%s:%d TelegramChannelDiffer 缺少 Cache 注入", pos.Filename, pos.Line)
			}
			return true
		})
	}
	if found == 0 {
		t.Fatal("未找到任何 TelegramChannelDiffer 构造点")
	}
}
