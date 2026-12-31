// Package manifest is the "no permission missed" guarantee (sprint 022 RFC section 3.2). Every route must
// declare how it is governed, by wrapping its middleware in exactly one of:
//
//	cosmos.Require(perm)      a catalogue permission
//	cosmos.Public()           no login (sign-in, webhooks, marketing)
//	cosmos.Self()             any signed-in person acting on their own account
//	cosmos.Capability(kind)   a link/token is the credential (guest table, order, call, preview, phone)
//
// The declaration functions themselves land with the stage-1 route migration. Until a module is migrated,
// its routes are listed in baseline.txt, and the test in this package is a RATCHET: a new undeclared route
// fails the build, and a migrated route must be removed from the baseline (the list only shrinks).
package manifest

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// declarers are the selector names that count as a Cosmos declaration (pkg alias "cosmos" or "manifest").
var declarers = map[string]bool{"Require": true, "RequireAny": true, "Public": true, "Self": true, "Capability": true}

// Route is one route registration found in source.
type Route struct {
	Key      string // "<file>:<METHOD> <path>#<n>" — stable across line moves
	Declared bool
}

// Scan parses every non-test Go file under the given roots and returns each route registration it finds,
// with whether any argument of the call is a Cosmos declaration.
func Scan(roots ...string) ([]Route, error) {
	var out []Route
	fset := token.NewFileSet()
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			if strings.Contains(path, "/internal/cosmos/") || strings.Contains(path, "/db/gen/") {
				return nil
			}
			srcBytes, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			f, perr := parser.ParseFile(fset, path, srcBytes, 0)
			if perr != nil {
				return perr
			}
			seen := map[string]int{}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !httpMethods[sel.Sel.Name] || len(call.Args) < 2 {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true // not a route registration (e.g. a client call with a computed path)
				}
				p, _ := strconv.Unquote(lit.Value)
				rel := strings.TrimPrefix(filepath.ToSlash(path), filepath.ToSlash(root))
				rel = strings.TrimPrefix(rel, "/")
				k := fmt.Sprintf("%s:%s %s", rel, sel.Sel.Name, p)
				seen[k]++
				dec := declares(call)
				if !dec && call.Ellipsis.IsValid() { // handlers passed as a slice: the declaration seeds the slice just above
					ln := fset.Position(call.Pos()).Line
					lines := strings.Split(string(srcBytes), "\n")
					for i := ln - 1; i >= 0 && i >= ln-14; i-- {
						if strings.Contains(lines[i], "cosmos.Public()") || strings.Contains(lines[i], "cosmos.Capability(") || strings.Contains(lines[i], "cosmos.Require(") {
							dec = true
							break
						}
					}
				}
				out = append(out, Route{Key: fmt.Sprintf("%s#%d", k, seen[k]), Declared: dec})
				return true
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func declares(call *ast.CallExpr) bool {
	found := false
	for _, a := range call.Args[1:] {
		ast.Inspect(a, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if s, ok := c.Fun.(*ast.SelectorExpr); ok && declarers[s.Sel.Name] {
				if x, ok := s.X.(*ast.Ident); ok && (x.Name == "cosmos" || x.Name == "manifest") {
					found = true
				}
			}
			return true
		})
	}
	return found
}

// LoadBaseline reads the list of not-yet-migrated routes (one key per line, # comments allowed).
func LoadBaseline(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l != "" && !strings.HasPrefix(l, "#") {
			out[l] = true
		}
	}
	return out, sc.Err()
}

// OrderViolations finds routes whose Cosmos declaration sits BEFORE the authenticator in the argument list.
// Cosmos reads the signed-in person, so it must run after the authenticator; declared first it refuses
// everyone with 401 (found by QA in sprint 022: 13 routes were unreachable for every role).
func OrderViolations(roots ...string) ([]string, error) {
	var out []string
	fset := token.NewFileSet()
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			if strings.Contains(path, "/internal/cosmos/") {
				return nil
			}
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return perr
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !httpMethods[sel.Sel.Name] || len(call.Args) < 2 {
					return true
				}
				if lit, ok := call.Args[0].(*ast.BasicLit); !ok || lit.Kind != token.STRING {
					return true
				}
				declAt, authAt := -1, -1
				for i, a := range call.Args[1:] {
					if c, ok := a.(*ast.CallExpr); ok {
						if s, ok := c.Fun.(*ast.SelectorExpr); ok && declarers[s.Sel.Name] {
							if x, ok := s.X.(*ast.Ident); ok && (x.Name == "cosmos" || x.Name == "manifest") && declAt < 0 {
								declAt = i
							}
						}
						if s, ok := c.Fun.(*ast.SelectorExpr); ok && strings.Contains(strings.ToLower(s.Sel.Name), "authenticator") && authAt < 0 {
							authAt = i
						}
					}
					if s, ok := a.(*ast.SelectorExpr); ok {
						nm := strings.ToLower(s.Sel.Name)
						if (nm == "auth" || strings.HasSuffix(nm, "auth")) && authAt < 0 {
							authAt = i
						}
					}
				}
				if declAt >= 0 && authAt >= 0 && declAt < authAt {
					out = append(out, fmt.Sprintf("%s:%d", path, fset.Position(call.Pos()).Line))
				}
				return true
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
