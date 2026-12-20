package life

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/specification"
)

func TestSpecGeneratedBusinessClients(t *testing.T) {
	t.Run("openapi.bot-generated-business-client", func(t *testing.T) {
		contract := specification.Begin(t)
		wire := contract.Wire("listSections")
		operations := assertGeneratedBusinessCalls(t)
		for _, invalid := range []bool{false, true} {
			pageSize := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wire.Request(r)
				if r.URL.Query().Get("semesterId") != "2" || r.URL.Query().Get("search") != "数学" {
					t.Errorf("unexpected filters: %s", r.URL)
				}
				if r.URL.Query().Get("pageSize") == "100" {
					pageSize = 100
				}
				body := wire.FixtureFile("sections.json")
				if invalid {
					body["pagination"].(map[string]any)["page"] = "wrong-type"
					wire.InvalidFixture(body)
				} else {
					wire.Fixture(body)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(body)
			}))
			rows, err := NewClient(server.URL, server.Client()).SectionCandidates(context.Background(), "数学", 2)
			server.Close()
			code := ""
			if len(rows) > 0 {
				code, _ = rows[0]["code"].(string)
			}
			name := "valid"
			if invalid {
				name = "malformed"
			}
			contract.Check(name, specification.Architecture{Operations: operations, RequestPageSize: pageSize, Rows: len(rows), Code: code, Error: err != nil})
		}
	})
}

// Check the decoder at every call site and report each operation once. A
// shared request path should not change the set of supported operations.
func assertGeneratedBusinessCalls(t *testing.T) []string {
	t.Helper()
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	directory, err := exec.Command("go", "list", "-f", "{{.Dir}}", "github.com/Life-USTC/client-core/server/openapi").Output()
	if err != nil {
		t.Fatal(err)
	}
	generated, err := parser.ParseFile(fset, filepath.Join(strings.TrimSpace(string(directory)), "client.gen.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	models := map[string]map[string]bool{}
	ast.Inspect(generated, func(node ast.Node) bool {
		spec, ok := node.(*ast.TypeSpec)
		if !ok || !strings.HasSuffix(spec.Name.Name, "Response") {
			return true
		}
		st, ok := spec.Type.(*ast.StructType)
		if !ok {
			return true
		}
		op := strings.TrimSuffix(spec.Name.Name, "Response")
		models[op] = map[string]bool{}
		for _, field := range st.Fields.List {
			// Vendor JSON media types generate Application…JSON200 fields.
			if len(field.Names) == 1 && strings.Contains(field.Names[0].Name, "JSON2") {
				if ptr, ok := field.Type.(*ast.StarExpr); ok {
					models[op][typeText(fset, ptr.X)] = true
				}
			}
		}
		return true
	})
	// Generated anyOf/oneOf wrappers hold raw JSON. A concrete branch declared
	// by their generated As method retains stronger field decoding than the wrapper.
	branches := generatedUnionBranches(fset, generated)
	for _, allowed := range models {
		for model := range allowed {
			for branch := range branches[model] {
				allowed[branch] = true
			}
		}
	}
	operations := make(map[string]struct{})
	err = filepath.WalkDir(filepath.Join(root, "internal/life"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		// Every generated operation call is directly consumed by the typed decoder.
		parents := map[ast.Node]ast.Node{}
		var stack []ast.Node
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			if len(stack) > 0 {
				parents[node] = stack[len(stack)-1]
			}
			stack = append(stack, node)
			return true
		})
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if receiver, ok := method.X.(*ast.Ident); ok {
				if receiver.Name == "api" && (method.Sel.Name == "NewClient" || method.Sel.Name == "NewClientWithRefresh" || method.Sel.Name == "ReadResponse" || method.Sel.Name == "DecodeResponseBody") {
					t.Errorf("untyped business transport at %s", fset.Position(call.Pos()))
				}
				if receiver.Name == "http" && (method.Sel.Name == "NewRequest" || method.Sel.Name == "NewRequestWithContext" || method.Sel.Name == "Get" || method.Sel.Name == "Post") {
					t.Errorf("handwritten HTTP business request at %s", fset.Position(call.Pos()))
				}
			}
			if method.Sel.Name == "DoJSON" || method.Sel.Name == "DoRaw" || method.Sel.Name == "Do" {
				t.Errorf("raw business request at %s", fset.Position(call.Pos()))
			}
			op := method.Sel.Name
			for _, suffix := range []string{"WithFormdataBody", "WithApplicationVndLifeUstcRemindersPlusJSONBody", "WithBody"} {
				op = strings.TrimSuffix(op, suffix)
			}
			allowed, generatedCall := models[op]
			if !generatedCall {
				return true
			}
			operations[op] = struct{}{}
			// Binary downloads have no generated JSON success model.
			if len(allowed) == 0 {
				return true
			}
			generic := generatedDecoder(call, parents)
			if generic == nil {
				t.Errorf("generated %s bypasses typed response at %s", op, fset.Position(call.Pos()))
				return true
			}

			actual := strings.ReplaceAll(typeText(fset, generic.Index), "openapi.", "")
			actual = strings.ReplaceAll(actual, "any", "interface{}")
			if !allowed[actual] {
				t.Errorf("%s decodes %s; declared responses %v", op, actual, allowed)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) == 0 {
		t.Fatal("no generated business operations inspected")
	}
	return slices.Sorted(maps.Keys(operations))
}

func generatedUnionBranches(fset *token.FileSet, file *ast.File) map[string]map[string]bool {
	unions := map[string]map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.TypeSpec)
		if !ok {
			return true
		}
		st, ok := spec.Type.(*ast.StructType)
		if ok && len(st.Fields.List) == 1 {
			field := st.Fields.List[0]
			if len(field.Names) == 1 && field.Names[0].Name == "union" && typeText(fset, field.Type) == "json.RawMessage" {
				unions[spec.Name.Name] = map[string]bool{}
			}
		}
		return true
	})
	for _, declaration := range file.Decls {
		method, ok := declaration.(*ast.FuncDecl)
		if !ok || method.Recv == nil || len(method.Recv.List) != 1 || method.Type.Results == nil || len(method.Type.Results.List) != 2 || len(method.Type.Params.List) != 0 {
			continue
		}
		branches := unions[typeText(fset, method.Recv.List[0].Type)]
		if branches == nil {
			continue
		}
		branch := typeText(fset, method.Type.Results.List[0].Type)
		if method.Name.Name == "As"+branch && typeText(fset, method.Type.Results.List[1].Type) == "error" {
			branches[branch] = true
		}
	}
	return unions
}

func TestGeneratedUnionBranchesRequireDeclaredConversion(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "generated.go", `package generated
import "encoding/json"
type ResponseUnion struct { union json.RawMessage }
type OtherUnion struct { union json.RawMessage }
type Plain struct { Data string }
type Branch struct { ID int }
func (ResponseUnion) AsBranch() (Branch, error) { return Branch{}, nil }
func (OtherUnion) AsOtherBranch() (OtherBranch, error) { return OtherBranch{}, nil }
func (Plain) AsUnrelated() (Unrelated, error) { return Unrelated{}, nil }
func (ResponseUnion) NotAConversion() (Unrelated, error) { return Unrelated{}, nil }
func (ResponseUnion) AsWrongResult() (WrongResult, bool) { return WrongResult{}, false }
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	branches := generatedUnionBranches(fset, file)
	if len(branches["ResponseUnion"]) != 1 || !branches["ResponseUnion"]["Branch"] || branches["Plain"] != nil {
		t.Fatalf("unexpected response branches: %#v", branches)
	}
	if len(branches["OtherUnion"]) != 1 || !branches["OtherUnion"]["OtherBranch"] {
		t.Fatalf("unrelated union branches mixed: %#v", branches)
	}
}

func typeText(fset *token.FileSet, expr ast.Expr) string {
	var out bytes.Buffer
	_ = format.Node(&out, fset, expr)
	return out.String()
}

func isTypedResponseDecoder(name string) bool {
	switch name {
	case "typedJSON", "typedJSONWithStage", "typedResponse", "typedDataList":
		return true
	}
	return false
}

// Follow the operation result to a typed decoder in its lexical statement block.
// Direct decoder calls retain their explicit model too.
func generatedDecoder(call *ast.CallExpr, parents map[ast.Node]ast.Node) *ast.IndexExpr {
	for node := ast.Node(call); node != nil; node = parents[node] {
		if parent, ok := parents[node].(*ast.CallExpr); ok {
			if generic, ok := parent.Fun.(*ast.IndexExpr); ok {
				if name, ok := generic.X.(*ast.Ident); ok && isTypedResponseDecoder(name.Name) {
					return generic
				}
			}
		}
		assignment, ok := node.(*ast.AssignStmt)
		if !ok {
			continue
		}
		if len(assignment.Lhs) == 0 {
			return nil
		}
		result, ok := assignment.Lhs[0].(*ast.Ident)
		if !ok {
			return nil
		}
		block, ok := parents[assignment].(*ast.BlockStmt)
		if !ok {
			return nil
		}
		seen := false
		for _, statement := range block.List {
			if statement == assignment {
				seen = true
				continue
			}
			if !seen {
				continue
			}
			var decoder *ast.IndexExpr
			overwritten := false
			ast.Inspect(statement, func(n ast.Node) bool {
				if a, ok := n.(*ast.AssignStmt); ok {
					for _, lhs := range a.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name == result.Name {
							overwritten = true
						}
					}
				}
				next, ok := n.(*ast.CallExpr)
				if !ok || len(next.Args) == 0 {
					return true
				}
				generic, ok := next.Fun.(*ast.IndexExpr)
				if !ok {
					return true
				}
				name, ok := generic.X.(*ast.Ident)
				if !ok || !isTypedResponseDecoder(name.Name) {
					return true
				}
				argument, ok := next.Args[0].(*ast.Ident)
				if ok && argument.Name == result.Name {
					decoder = generic
				}
				return true
			})
			if overwritten {
				return nil
			}
			if decoder != nil {
				return decoder
			}
		}
		return nil
	}
	return nil
}
