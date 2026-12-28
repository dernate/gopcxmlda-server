// Package layout has no code, only tests that hold the packages of this module
// against ADR-012: which one may import which, and that what an application can
// use is complete without the internal ones.
package layout

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module = "github.com/dernate/gopcxmlda-server"
	root   = "../.."
)

// mayImport has every package of the module, with the other packages of the
// module that its code, without its tests, may import.
var mayImport = map[string][]string{
	"xmlda":               {"internal/lexical", "internal/valuecheck"},
	"backend":             {"xmlda"},
	"backend/backendtest": {"backend", "xmlda"},
	"clock":               {},
	"clock/clocktest":     {"clock"},
	"telemetry":           {},
	"server": {"backend", "clock", "telemetry", "xmlda", "internal/capture", "internal/element", "internal/quality", "internal/repeated",
		"internal/soap", "internal/subscription", "internal/valuecheck", "internal/wire"},

	"internal/capture":      {},
	"internal/element":      {},
	"internal/layout":       {},
	"internal/lexical":      {},
	"internal/logtest":      {},
	"internal/quality":      {"xmlda"},
	"internal/repeated":     {},
	"internal/schemacheck":  {"internal/capture"},
	"internal/soap":         {},
	"internal/subscription": {"backend", "clock", "telemetry", "xmlda", "internal/quality", "internal/repeated"},
	"internal/valuecheck":   {},
	"internal/wire":         {"xmlda", "internal/element", "internal/lexical", "internal/valuecheck"},

	"examples/basic-server":               {"backend", "server", "telemetry", "xmlda", "examples/basic-server/memorybackend"},
	"examples/basic-server/memorybackend": {"backend", "server", "telemetry", "xmlda"},

	// They are in a module of their own, whose tests may use internal packages.
	// These two show that nobody needs them.
	"test/dockerintegration/plantbackend": {"backend", "server", "telemetry", "xmlda"},
	"test/dockerintegration/server":       {"backend", "server", "telemetry", "xmlda", "test/dockerintegration/plantbackend"},
}

// isPublic reports whether an application can import the package.
func isPublic(pkg string) bool {
	return !strings.HasPrefix(pkg, "test/") && !slices.Contains(strings.Split(pkg, "/"), "internal")
}

// TestImports has every file but the tests, whatever its build constraints.
func TestImports(t *testing.T) {
	seen := map[string]bool{}
	for name, file := range sources(t) {
		pkg := path.Dir(name)
		seen[pkg] = true
		allowed, ok := mayImport[pkg]
		if !ok {
			t.Errorf("package %s is not in the list of this test; which packages may it import?", pkg)
			continue
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if imported == "encoding/xml" && (pkg == "xmlda" || strings.HasPrefix(pkg, "backend")) {
				t.Errorf("%s imports encoding/xml; XML is up to internal/wire", name)
			}
			own, ok := strings.CutPrefix(imported, module+"/")
			if ok && !slices.Contains(allowed, own) {
				t.Errorf("%s imports %s; package %s may only import %q of this module", name, own, pkg, allowed)
			}
		}
	}
	for pkg := range mayImport {
		if !seen[pkg] && pkg != "internal/layout" {
			t.Errorf("there is no package %s", pkg)
		}
	}
}

// sources returns the files of the packages that TestImports looks at, by their
// slash-separated path in the repository.
func sources(t *testing.T) map[string]*ast.File {
	t.Helper()
	files := map[string]*ast.File{}
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") ||
			strings.HasPrefix(rel, "test/") && mayImport[path.Dir(rel)] == nil {
			return nil
		}
		files[rel], err = parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// goPackage is what "go list -json" says of a package.
type goPackage struct {
	ImportPath string
	Export     string // a file with its exported declarations
}

// list returns the packages and everything that they depend on.
func list(t *testing.T, packages string, flags ...string) []goPackage {
	t.Helper()
	args := append([]string{"list", "-deps", "-json=ImportPath,Export"}, flags...)
	cmd := exec.Command("go", append(args, packages)...)
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("go list: ", err)
	}
	var pkgs []goPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg goPackage
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			return pkgs
		} else if err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, pkg)
	}
}

// TestVocabularyIsWithoutXML: not even indirectly does package xmlda depend on
// encoding/xml, which would write a Value as an empty element.
func TestVocabularyIsWithoutXML(t *testing.T) {
	pkgs := list(t, "./xmlda")
	if len(pkgs) < 2 {
		t.Fatalf("xmlda depends on nothing: %v", pkgs)
	}
	for _, pkg := range pkgs {
		if pkg.ImportPath == "encoding/xml" {
			t.Error("package xmlda depends on encoding/xml")
		}
	}
}

// publicPackages returns the packages that an application can import.
func publicPackages(t *testing.T) map[string]*types.Package {
	t.Helper()
	exports := map[string]string{}
	for _, pkg := range list(t, "./...", "-export") {
		exports[pkg.ImportPath] = pkg.Export
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(p string) (io.ReadCloser, error) { return os.Open(exports[p]) })
	public := map[string]*types.Package{}
	for name := range mayImport {
		if !isPublic(name) {
			continue
		}
		pkg, err := imp.Import(module + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if pkg.Name() != "main" {
			public[name] = pkg
		}
	}
	return public
}

// api goes through the types that an application meets in the declaration of
// obj: in signatures, exported fields and exported methods, but not in what is
// not exported. It calls visit for each named type of this module, with the way
// to it.
type api struct {
	visit func(where string, name *types.TypeName)
	seen  map[types.Type]bool
}

func (a api) object(obj types.Object) {
	where := strings.TrimPrefix(obj.Pkg().Path(), module+"/") + "." + obj.Name()
	if name, ok := obj.(*types.TypeName); ok {
		a.declaration(where, name)
		return
	}
	a.typ(where, obj.Type())
}

// declaration goes through what a type consists of.
func (a api) declaration(where string, name *types.TypeName) {
	if a.seen[name.Type()] {
		return
	}
	a.seen[name.Type()] = true
	switch t := name.Type().(type) {
	case *types.Alias:
		a.params(where, t.TypeParams())
		a.typ(where, t.Rhs())
	case *types.Named:
		a.params(where, t.TypeParams())
		a.typ(where, t.Underlying())
		for m := range t.Methods() {
			if m.Exported() {
				a.typ(where+"."+m.Name(), m.Type())
			}
		}
	}
}

func (a api) params(where string, params *types.TypeParamList) {
	for p := range params.TypeParams() {
		a.typ(where, p.Constraint())
	}
}

func (a api) typ(where string, t types.Type) {
	named := func(name *types.TypeName, args *types.TypeList) {
		for arg := range args.Types() {
			a.typ(where, arg)
		}
		if name.Pkg() == nil || !strings.HasPrefix(name.Pkg().Path(), module+"/") {
			return
		}
		a.visit(where, name)
		if !name.Exported() {
			// It is not declared for an application, but it can use the methods
			// and exported fields of a value that it gets.
			a.declaration(where+"."+name.Name(), name)
		}
	}
	switch t := t.(type) {
	case *types.Alias:
		named(t.Obj(), t.TypeArgs())
	case *types.Named:
		named(t.Obj(), t.TypeArgs())
	case *types.Pointer:
		a.typ(where+"*", t.Elem())
	case *types.Slice:
		a.typ(where, t.Elem())
	case *types.Array:
		a.typ(where, t.Elem())
	case *types.Chan:
		a.typ(where, t.Elem())
	case *types.Map:
		a.typ(where, t.Key())
		a.typ(where, t.Elem())
	case *types.Signature:
		a.params(where, t.TypeParams())
		for v := range t.Params().Variables() {
			a.typ(where+"()", v.Type())
		}
		for v := range t.Results().Variables() {
			a.typ(where+" result", v.Type())
		}
	case *types.Struct:
		for f := range t.Fields() {
			if f.Exported() || f.Embedded() {
				a.typ(where+"."+f.Name(), f.Type())
			}
		}
	case *types.Interface:
		for m := range t.ExplicitMethods() {
			if m.Exported() {
				a.typ(where+"."+m.Name(), m.Type())
			}
		}
		for e := range t.EmbeddedTypes() {
			a.typ(where, e)
		}
	case *types.Union:
		for term := range t.Terms() {
			a.typ(where, term.Type())
		}
	}
}

// forEachMention calls visit for each mention of a type of this module in the
// exported declarations of the public packages.
func forEachMention(t *testing.T, visit func(where string, name *types.TypeName)) {
	t.Helper()
	for _, pkg := range publicPackages(t) {
		a := api{visit: visit, seen: map[types.Type]bool{}}
		for _, name := range pkg.Scope().Names() {
			if obj := pkg.Scope().Lookup(name); obj.Exported() {
				a.object(obj)
			}
		}
	}
}

// TestAPI_HasNoInternalTypes: an application could not name such a type, nor
// find its documentation.
func TestAPI_HasNoInternalTypes(t *testing.T) {
	mentions := 0
	forEachMention(t, func(where string, name *types.TypeName) {
		mentions++
		if pkg := strings.TrimPrefix(name.Pkg().Path(), module+"/"); !isPublic(pkg) {
			t.Errorf("%s is exported and has the type %s of package %s", where, name.Name(), pkg)
		}
	})
	if mentions < 100 {
		t.Errorf("only %d types found", mentions)
	}
}

// TestAPI_NobodyMakesVendorContent: a value that passes CheckEncodable can be
// sent. For the content of a type that package xmlda does not know this holds
// because it always comes from a document that has been read: package
// internal/wire hands it over with valuecheck.SetRaw, after a check. So nothing
// exported may take a RawValue or make a Value of anything not listed here, and
// nobody else may use the functions that skip a check. What this does not
// prevent is that somebody writes into the bytes that Value.Raw returns.
func TestAPI_NobodyMakesVendorContent(t *testing.T) {
	want := map[string]bool{}
	for name := range strings.FieldsSeq(`ArrayValue Bool Bytes Date DateTime DecimalValue Duration Float32 Float64 Int8 Int16
		Int32 Int64 Nil QNameValue QualityValue String Time Uint8 Uint16 Uint32 Uint64`) {
		want["xmlda.New"+name+" result"] = true
	}
	want["xmlda.Value.ConvertTo result"] = true
	want["xmlda.Array.Any result"] = true
	got := map[string]bool{}
	forEachMention(t, func(where string, name *types.TypeName) {
		switch name.Pkg().Path() + "." + name.Name() {
		case module + "/xmlda.RawValue":
			if where != "xmlda.Value.Raw result" {
				t.Errorf("%s has a RawValue; only Value.Raw may", where)
			}
		case module + "/xmlda.Value":
			if strings.Contains(where, " result") {
				got[where] = true
			}
			if strings.HasPrefix(where, "xmlda.") && strings.HasSuffix(where, "()*") {
				t.Errorf("%s has a pointer to a Value and could change what has been checked", where)
			}
		}
	})
	if !maps.Equal(got, want) {
		for where := range got {
			if !want[where] {
				t.Errorf("%s is a Value. Can it have content nobody has checked? If not, list it here", where)
			}
		}
		for where := range want {
			if !got[where] {
				t.Errorf("there is no %s", where)
			}
		}
	}

	// A method that changes a value, like UnmarshalText, would be another way.
	xmlda := publicPackages(t)["xmlda"]
	for _, name := range []string{"Value", "Array"} {
		typ := xmlda.Scope().Lookup(name).Type().(*types.Named)
		for m := range typ.Methods() {
			if _, ok := m.Signature().Recv().Type().(*types.Pointer); ok && m.Exported() {
				t.Errorf("%s.%s has a pointer receiver and could change what has been checked", name, m.Name())
			}
		}
		for f := range typ.Underlying().(*types.Struct).Fields() {
			if f.Exported() || f.Embedded() {
				t.Errorf("anybody can set %s.%s", name, f.Name())
			}
		}
	}

	unchecked := []string{"SetRaw", "SetDuration", "AllowLongNamespace", "SharedContent"}
	uses := map[string]bool{}
	for name, file := range sources(t) {
		ast.Inspect(file, func(n ast.Node) bool {
			// Whatever the name of the import. xmlda/checked.go sets them.
			if id, ok := n.(*ast.Ident); ok && slices.Contains(unchecked, id.Name) && path.Dir(name) != "internal/valuecheck" {
				uses[id.Name] = true
				if path.Dir(name) != "internal/wire" && name != "xmlda/checked.go" && (id.Name != "SharedContent" || name != "server/limits.go") {
					t.Errorf("%s uses valuecheck.%s; only internal/wire may", name, id.Name)
				}
			}
			return true
		})
	}
	if len(uses) != len(unchecked) {
		t.Errorf("found only %v of the functions %v", uses, unchecked)
	}
}
