// Package layout has no code, only tests that hold the packages of this module
// against ADR-012: which one may import which, and that what an application can
// use is complete without the internal ones.
package layout

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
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
	"server": {"backend", "clock", "telemetry", "xmlda", "internal/backendslots", "internal/capture", "internal/element", "internal/quality", "internal/repeated",
		"internal/soap", "internal/subscription", "internal/valuecheck", "internal/wire"},

	"internal/backendslots": {},
	"internal/capture":      {},
	"internal/element":      {},
	"internal/layout":       {},
	"internal/lexical":      {},
	"internal/logtest":      {},
	"internal/quality":      {"xmlda"},
	"internal/repeated":     {},
	"internal/schemacheck":  {"internal/capture"},
	"internal/soap":         {},
	"internal/subscription": {"backend", "clock", "telemetry", "xmlda", "internal/backendslots", "internal/quality", "internal/repeated", "internal/valuecheck"},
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
		switch {
		case seen[pkg] || pkg == "internal/layout":
		case strings.HasPrefix(pkg, "test/") && !inRepository(t):
			t.Logf("NOT CHECKED: package %s is in a module of its own, which a download of this module does not include", pkg)
		default:
			t.Errorf("there is no package %s", pkg)
		}
	}
}

// inRepository reports whether this is a clone or worktree of the repository,
// where nothing may be missing, and not the module as the go command downloads
// it.
func inRepository(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(root, ".git"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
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
			// Not testdata: "./..." does not include a package there, but an
			// application can import it.
			if rel != "." && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") ||
			strings.HasPrefix(rel, "test/") && mayImport[path.Dir(rel)] == nil {
			return nil
		}
		files[rel], err = parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution|parser.ParseComments)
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

// configuration is what decides which files belong to a package.
type configuration struct{ goos, goarch, tag string }

// configurations returns the present configuration first and then as many
// others as it takes for each file of the public packages, and of what they
// consist of, to be in one of them. A file for another system, or with a build
// tag, can declare something exported like any other.
func configurations(t *testing.T) []configuration {
	t.Helper()
	present := configuration{goos: runtime.GOOS, goarch: runtime.GOARCH}
	found := []configuration{present}
	isIn := func(name string, c configuration) bool {
		build := build.Default
		build.GOOS, build.GOARCH, build.BuildTags = c.goos, c.goarch, []string{c.tag}
		ok, err := build.MatchFile(filepath.Join(root, path.Dir(name)), path.Base(name))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for name, file := range sources(t) {
		if strings.HasPrefix(name, "test/") || slices.ContainsFunc(found, func(c configuration) bool { return isIn(name, c) }) {
			continue
		}
		others := []configuration{}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				expr, err := constraint.Parse(comment.Text)
				if err != nil {
					continue // an ordinary comment
				}
				expr.Eval(func(tag string) bool {
					others = append(others, configuration{present.goos, present.goarch, tag})
					return false
				})
			}
		}
		out, err := exec.Command("go", "tool", "dist", "list").Output()
		if err != nil {
			t.Fatal("go tool dist list: ", err)
		}
		for platform := range strings.FieldsSeq(string(out)) {
			goos, goarch, _ := strings.Cut(platform, "/")
			others = append(others, configuration{goos, goarch, ""})
		}
		i := slices.IndexFunc(others, func(c configuration) bool { return isIn(name, c) })
		if i < 0 {
			t.Errorf("%s: no system and no single build tag of the file includes it, so nobody checks what it declares", name)
			continue
		}
		found = append(found, others[i])
	}
	return found
}

// list returns the packages and everything that they depend on.
func list(t *testing.T, c configuration, packages string, flags ...string) []goPackage {
	t.Helper()
	args := append([]string{"list", "-deps", "-json=ImportPath,Export", "-buildvcs=false", "-tags=" + c.tag}, flags...)
	cmd := exec.Command("go", append(args, packages)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS="+c.goos, "GOARCH="+c.goarch)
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
	for _, c := range configurations(t) {
		pkgs := list(t, c, "./xmlda")
		if len(pkgs) < 2 {
			t.Fatalf("xmlda depends on nothing: %v", pkgs)
		}
		for _, pkg := range pkgs {
			if pkg.ImportPath == "encoding/xml" {
				t.Errorf("package xmlda depends on encoding/xml %v", c)
			}
		}
	}
}

// publicPackages returns the packages that an application can import, as they
// are in the configuration.
func publicPackages(t *testing.T, c configuration) map[string]*types.Package {
	t.Helper()
	exports := map[string]string{}
	for _, pkg := range list(t, c, "./...", "-export") {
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
	// any is called for each interface without methods, in which anything can be.
	any  func(where string)
	seen map[types.Type]bool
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
		if name.Pkg() == nil && name.Name() == "any" {
			a.any(where)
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
		a.typ(where+"[]", t.Elem())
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
		if t.Empty() {
			a.any(where)
		}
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

// forEachMention calls named for each mention of a type of this module in the
// exported declarations of the public packages, and anything for each mention
// of an interface without methods. It does so for all configurations, so that
// most mentions come more than once.
func forEachMention(t *testing.T, named func(where string, name *types.TypeName), anything func(where string)) {
	t.Helper()
	for _, c := range configurations(t) {
		for _, pkg := range publicPackages(t, c) {
			a := api{visit: named, any: anything, seen: map[types.Type]bool{}}
			for _, name := range pkg.Scope().Names() {
				if obj := pkg.Scope().Lookup(name); obj.Exported() {
					a.object(obj)
				}
			}
		}
	}
}

// compare reports the differences between the places found and those listed.
func compare(t *testing.T, what string, got, want map[string]bool, question string) {
	t.Helper()
	for where := range got {
		if !want[where] {
			t.Errorf("%s mentions %s. %s If not, list it here", where, what, question)
		}
	}
	for where := range want {
		if !got[where] {
			t.Errorf("%s does not mention %s any more", where, what)
		}
	}
}

// TestAPI_HasNoInternalTypes: an application could not name such a type, nor
// find its documentation.
//
// What it does not prove, because the declarations do not show it:
//
//   - that no error, and nothing else that is declared as an interface with
//     methods, has an internal type in it. An application can get at that with
//     errors.As only by naming the type, which it cannot, but it sees the name
//     of the type with %T.
//   - the same for the places with an any. They are listed, so that a new one is
//     noticed, but what is in them is not known.
func TestAPI_HasNoInternalTypes(t *testing.T) {
	want := map[string]bool{"backend.Result": true} // its type parameter
	for _, method := range []string{"Debug", "Info", "Warn", "Error"} {
		want["telemetry.Logger."+method+"()[]"] = true
	}
	mentions, got := 0, map[string]bool{}
	forEachMention(t, func(where string, name *types.TypeName) {
		mentions++
		if pkg := strings.TrimPrefix(name.Pkg().Path(), module+"/"); !isPublic(pkg) {
			t.Errorf("%s is exported and has the type %s of package %s", where, name.Name(), pkg)
		}
	}, func(where string) { got[where] = true })
	if mentions < 100 {
		t.Errorf("only %d types found", mentions)
	}
	compare(t, "any", got, want, "Can something of an internal type be in it, or vendor content that nobody has checked?")
}

// TestAPI_NobodyMakesVendorContent: a value that passes CheckEncodable can be
// sent. For the content of a type that package xmlda does not know this holds
// because it always comes from a document that has been read: package
// internal/wire hands it over with valuecheck.SetRaw, after a check. So nothing
// exported may take a RawValue, whatever has to do with a Value or an Array is
// listed here, and nobody else may use the functions that skip a check or hand
// out what must not be changed. That a value does not change with what an
// accessor returned is tested in package xmlda.
//
// What it does not prove:
//
//   - that the functions listed do what they are listed for. That NewBytes, say,
//     makes no vendor's value is not looked at.
//   - that nothing is done by way of an error, another interface with methods,
//     or an any (see TestAPI_HasNoInternalTypes); a function could take an any
//     that has to be a *Value.
//   - that internal/wire, and the other files that may use a function of
//     valuecheck, use it as they should, and do not pass it on to somebody else.
func TestAPI_NobodyMakesVendorContent(t *testing.T) {
	values, arrays := map[string]bool{}, map[string]bool{}
	for name := range strings.FieldsSeq(`ArrayValue Bool Bytes Date DateTime DecimalValue Duration Float32 Float64 Int8 Int16
		Int32 Int64 Nil QNameValue QualityValue String Time Uint8 Uint16 Uint32 Uint64`) {
		values["xmlda.New"+name+" result"] = true
	}
	for _, where := range []string{
		"xmlda.Value.ConvertTo result", "xmlda.Value.Equal()", "xmlda.Array.Any result[]", "xmlda.NewAnyArray()[]",
		// What passes between the server and the backend.
		"backend.ItemSample.Value", "backend.Property.Value", "backend.WriteOutcome.Value*", "backend.WriteRequestItem.Value",
		"backend/backendtest.Fixture.WriteValue",
	} {
		values[where] = true
	}
	for name := range strings.FieldsSeq(`Any Bool DateTime Decimal Float32 Float64 Int8 Int16 Int32 Int64 NullableString String
		Uint16 Uint32 Uint64`) {
		arrays["xmlda.New"+name+"Array result"] = true
	}
	arrays["xmlda.Value.Array result"] = true
	arrays["xmlda.NewArrayValue()"] = true

	gotValues, gotArrays := map[string]bool{}, map[string]bool{}
	forEachMention(t, func(where string, name *types.TypeName) {
		switch name.Pkg().Path() + "." + name.Name() {
		case module + "/xmlda.RawValue":
			if where != "xmlda.Value.Raw result" {
				t.Errorf("%s has a RawValue; only Value.Raw may", where)
			}
		case module + "/xmlda.Value":
			gotValues[where] = true
		case module + "/xmlda.Array":
			gotArrays[where] = true
		}
	}, func(string) {})
	const question = "Can it have content nobody has checked, or change a value that has been checked?"
	compare(t, "a Value", gotValues, values, question)
	compare(t, "an Array", gotArrays, arrays, question)

	// A method that changes a value, like UnmarshalText, would be another way.
	for _, c := range configurations(t) {
		xmlda := publicPackages(t, c)["xmlda"]
		for _, name := range []string{"Value", "Array"} {
			typ := xmlda.Scope().Lookup(name).Type().(*types.Named)
			for m := range typ.Methods() {
				// Value.UnmarshalText changes nothing: it only returns an error, as
				// TestValue_CannotBeDecoded in package xmlda checks, so that
				// decoding into a Value does not silently leave it empty. Its
				// receiver is a pointer because a struct that embeds a nil *Value
				// would otherwise panic when it is decoded.
				if name == "Value" && m.Name() == "UnmarshalText" {
					continue
				}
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
	}

	// The packages or files that may use what valuecheck has, apart from
	// xmlda/checked.go, which sets most of it.
	users := map[string][]string{
		"SetRaw":             {"internal/wire"},
		"SetDuration":        {"internal/wire"},
		"AllowLongNamespace": {"internal/wire"},
		"RawText":            {"internal/wire", "xmlda/encodable.go"},
		"SharedContent":      {"internal/wire", "server/limits.go"},
		"ElementsOf":         {"internal/subscription"},
	}
	used := map[string]bool{}
	for name, file := range sources(t) {
		if path.Dir(name) == "internal/valuecheck" {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			// Whatever the name of the import.
			if id, ok := n.(*ast.Ident); ok && users[id.Name] != nil {
				used[id.Name] = true
				if name != "xmlda/checked.go" && !slices.Contains(users[id.Name], name) && !slices.Contains(users[id.Name], path.Dir(name)) {
					t.Errorf("%s uses valuecheck.%s; only %v may", name, id.Name, users[id.Name])
				}
			}
			return true
		})
	}
	if len(used) != len(users) {
		t.Errorf("found only %v of the functions %v", used, users)
	}
}
