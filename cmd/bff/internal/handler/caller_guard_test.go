package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"testing"
)

// A handler that changes something in Kubernetes for a user must use the
// caller's client (DynFor, KubeFor), never the BFF's own. This test reads the
// handler source and names every function that makes a Kubernetes change and
// also reaches for one of the BFF's own clients without going through DynFor
// or KubeFor. Access reviews and token reviews are checks, not changes.
//
// It cannot follow a client through a helper: a helper that hands back a
// resource built from the BFF's own client must itself take the client from
// DynFor or KubeFor, and it is flagged here when it also changes something.

var changeMethods = map[string]bool{
	"Create": true, "Update": true, "UpdateStatus": true, "Patch": true, "Delete": true, "DeleteCollection": true,
}

var ownClientFields = map[string]bool{"dynClient": true, "dynamicClient": true, "k8sClient": true}

// chainHas reports whether a selector or call chain passes through name.
func chainHas(e ast.Expr, name string) bool {
	for {
		switch x := e.(type) {
		case *ast.CallExpr:
			e = x.Fun
		case *ast.SelectorExpr:
			if x.Sel.Name == name {
				return true
			}
			e = x.X
		default:
			return false
		}
	}
}

func TestHandlersChangeKubernetesAsTheCaller(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = file
	}
	var offenders []string
	for fname, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			changes, usesOwn := false, false
			// own client fields that are an argument of DynFor or KubeFor, or only compared with nil, are fine.
			wrapped := map[*ast.SelectorExpr]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				// Asking whether a client is configured does not use it.
				if be, ok := n.(*ast.BinaryExpr); ok && (be.Op == token.EQL || be.Op == token.NEQ) {
					for _, side := range []ast.Expr{be.X, be.Y} {
						if sel, ok := side.(*ast.SelectorExpr); ok {
							wrapped[sel] = true
						}
					}
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "DynFor" || id.Name == "KubeFor") {
					for _, a := range call.Args {
						if sel, ok := a.(*ast.SelectorExpr); ok {
							wrapped[sel] = true
						}
					}
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && changeMethods[sel.Sel.Name] &&
					!chainHas(sel.X, "SubjectAccessReviews") && !chainHas(sel.X, "TokenReviews") {
					changes = true
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && ownClientFields[sel.Sel.Name] && !wrapped[sel] {
					usesOwn = true
				}
				return true
			})
			if changes && usesOwn {
				offenders = append(offenders, fname+": "+fn.Name.Name)
			}
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Errorf("these functions change Kubernetes through the BFF's own client; take it from DynFor or KubeFor:\n  %s",
			strings.Join(offenders, "\n  "))
	}
}
