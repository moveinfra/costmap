package gcp

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// implicitPermissions are in the role file but named by no call: Google checks them on the quota project of user
// credentials (the x-goog-user-project header), not on a request of CostMap's own.
var implicitPermissions = map[string]bool{"serviceusage.services.use": true}

// filePermissions reads docs/gcp-permissions.json.
func filePermissions(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "gcp-permissions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Stage       string   `json:"stage"`
		Permissions []string `json:"includedPermissions"`
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields() // the file must stay a role definition gcloud accepts
	if err := dec.Decode(&role); err != nil {
		t.Fatalf("docs/gcp-permissions.json: %v", err)
	}
	if role.Title == "" || role.Stage != "GA" || len(role.Permissions) == 0 {
		t.Fatalf("docs/gcp-permissions.json is not a complete role: %+v", role)
	}
	out := map[string]bool{}
	for _, p := range role.Permissions {
		if out[p] {
			t.Errorf("%s twice", p)
		}
		out[p] = true
	}
	if !sort.StringsAreSorted(role.Permissions) {
		t.Error("keep the permissions sorted")
	}
	return out
}

// sourcePermissions collects the perm fields of the call literals in the package's own source, tests left out.
func sourcePermissions(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	out := map[string]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := cl.Type.(*ast.Ident); !ok || id.Name != "call" {
				return true
			}
			for _, e := range cl.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					t.Errorf("%s: call literal without field names", fset.Position(cl.Pos()))
					continue
				}
				if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "perm" {
					continue
				}
				lit, ok := kv.Value.(*ast.BasicLit)
				if !ok {
					t.Errorf("%s: perm must be a string literal", fset.Position(kv.Pos()))
					continue
				}
				v, _ := strconv.Unquote(lit.Value)
				out[v] = fset.Position(lit.Pos()).String()
			}
			return true
		})
	}
	return out
}

// TestPermissionsFileMatchesTheSource: every permission a request needs is in docs/gcp-permissions.json, and the
// file holds nothing the code does not use.
func TestPermissionsFileMatchesTheSource(t *testing.T) {
	file := filePermissions(t)
	src := sourcePermissions(t)
	if len(src) < 10 {
		t.Fatalf("only %d permissions found in the source", len(src))
	}
	for p, where := range src {
		if !file[p] {
			t.Errorf("%s (used at %s) is missing from docs/gcp-permissions.json", p, where)
		}
	}
	for p := range file {
		if _, ok := src[p]; !ok && !implicitPermissions[p] {
			t.Errorf("docs/gcp-permissions.json holds %s, which the code does not use", p)
		}
		if strings.Contains(p, ".create") || strings.Contains(p, ".delete") || strings.Contains(p, ".update") ||
			strings.Contains(p, ".set") || strings.Contains(p, ".stop") || strings.Contains(p, ".start") {
			t.Errorf("%s is not a read permission", p)
		}
	}
}

// TestNoWritingMethodInTheSource: the package names no HTTP method but GET.
func TestNoWritingMethodInTheSource(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range []string{"MethodPost", "MethodPut", "MethodPatch", "MethodDelete", `"POST"`, `"PUT"`, `"PATCH"`, `"DELETE"`} {
			if strings.Contains(string(b), m) {
				t.Errorf("%s names %s", path, m)
			}
		}
	}
}
