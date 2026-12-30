package k8s

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoUnallowlistedEventListerListCalls guards against accidentally adding
// full-list Event scans in internal/ code. Events are stored compactly in the
// informer cache; calling Events().List(...) materializes every cached Event
// (hundreds of MiB on large clusters). New readers should use ForEachEvent or
// FilterEvents instead.
func TestNoUnallowlistedEventListerListCalls(t *testing.T) {
	type funcKey struct {
		file string
		name string
	}
	allowlist := map[funcKey]bool{
		{file: "internal/k8s/fetch.go", name: "FetchResourceList"}:       true, // shared Events list (guarded by pre-list count limit)
		{file: "internal/server/server.go", name: "handleListResources"}: true, // /api/resources/events (guarded by pre-list count limit)
		{file: "internal/server/server.go", name: "handleEvents"}:        true, // /api/events (guarded by pre-list count limit)
	}

	root := filepath.Join("..", "..")
	internalDir := filepath.Join(root, "internal")
	fset := token.NewFileSet()

	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if allowlist[funcKey{file: rel, name: fn.Name.Name}] {
				continue
			}
			checkFuncForEventListerList(t, fset, rel, fn)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}

func checkFuncForEventListerList(t *testing.T, fset *token.FileSet, rel string, fn *ast.FuncDecl) {
	t.Helper()

	// Collect any local variable assigned from a *.Events() call in this function.
	eventVars := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range stmt.Rhs {
				if i >= len(stmt.Lhs) {
					break
				}
				if isEventListerExpr(rhs, eventVars) {
					if id, ok := stmt.Lhs[i].(*ast.Ident); ok && id.Name != "_" {
						eventVars[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for i, val := range stmt.Values {
				if i >= len(stmt.Names) {
					break
				}
				if isEventListerExpr(val, eventVars) && stmt.Names[i].Name != "_" {
					eventVars[stmt.Names[i].Name] = true
				}
			}
		}
		return true
	})

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			// Direct <eventLister>.List(...) or <eventLister>.Events(ns).List(...)
			if fun.Sel.Name == "List" && isEventListerExpr(fun.X, eventVars) {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d (%s) materializes all cached Events via full List; use ResourceCache.ForEachEvent or FilterEvents instead", rel, pos.Line, fn.Name.Name)
			}
			// Qualified helper call passing an EventLister into audit.ListNamespaced(...)
			if fun.Sel.Name == "ListNamespaced" {
				for _, arg := range call.Args {
					if isEventListerExpr(arg, eventVars) {
						pos := fset.Position(call.Pos())
						t.Errorf("%s:%d (%s) materializes all cached Events via ListNamespaced; use FilterEventsNamespaced or ForEachEvent instead", rel, pos.Line, fn.Name.Name)
					}
				}
			}
		case *ast.Ident:
			// Unqualified ListNamespaced(...) inside package audit.
			if fun.Name == "ListNamespaced" {
				for _, arg := range call.Args {
					if isEventListerExpr(arg, eventVars) {
						pos := fset.Position(call.Pos())
						t.Errorf("%s:%d (%s) materializes all cached Events via ListNamespaced; use FilterEventsNamespaced or ForEachEvent instead", rel, pos.Line, fn.Name.Name)
					}
				}
			}
		}
		return true
	})
}

// isEventListerExpr reports whether expr is a *.Events() call, a tracked
// EventLister variable, or a chained .Events(ns) call on either.
func isEventListerExpr(expr ast.Expr, eventVars map[string]bool) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return eventVars[e.Name]
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Events" {
			return false
		}
		// *.Events() (0 args) or <eventLister>.Events(ns) (1 arg)
		if len(e.Args) == 0 {
			return true
		}
		return len(e.Args) == 1 && isEventListerExpr(sel.X, eventVars)
	}
	return false
}
