package server

import (
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestBackendCalls_EverySite lists the places that call a method of the
// backend: one with the name and signature of a method of an interface of
// package backend, whatever it is called on. Each has to take a slot of
// Config.MaxConcurrentBackendCalls: add a place here only if it does, by
// observeBackend, callBackend (createCall, readForPoll) or a ticket of its own.
// It does not see a call by reflection, nor one from another package; that a
// listed place does take a slot, TestBackendCalls_Bound tests.
func TestBackendCalls_EverySite(t *testing.T) {
	want := []string{
		"server/browse.go handleBrowse Browser.Browse",
		"server/getproperties.go handleGetProperties PropertyReader.GetProperties",
		"server/getstatus.go handleGetStatus StatusProvider.GetStatus",
		"server/handler.go statusFor StatusProvider.GetStatus",
		"server/handler.go statusFor StatusProvider.GetStatus",
		"server/read.go handleRead Reader.Read",
		"server/readback.go readRecovered Reader.Read",
		"server/write.go writeRecovered Writer.Write",
		"subscription/calls.go readForPoll Reader.Read",
		"subscription/create.go Create Reader.Read",
		"subscription/create.go deadbands PropertyReader.GetProperties",
		"subscription/create.go reviseSamplingRates SamplingRateReviser.ReviseSamplingRates",
		"subscription/push.go startPush ChangeNotifier.WatchItems",
	}
	fset := token.NewFileSet()
	// The importer type-checks from source. With cgo it would run the C
	// compiler for net and others, which need not be there and leaves files in
	// the temporary folder; it reads build.Default, which is put back.
	cgo := build.Default.CgoEnabled
	build.Default.CgoEnabled = false
	t.Cleanup(func() { build.Default.CgoEnabled = cgo })
	imp := importer.ForCompiler(fset, "source", nil)
	// The methods of package backend's interfaces, by name.
	backendPkg, err := imp.Import("github.com/dernate/gopcxmlda-server/backend")
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string]*types.Func{}
	owners := map[string]string{}
	for _, name := range backendPkg.Scope().Names() {
		declared, ok := backendPkg.Scope().Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		if iface, ok := declared.Type().Underlying().(*types.Interface); ok {
			for m := range iface.Methods() {
				methods[m.Name()], owners[m.Name()] = m, name
			}
		}
	}
	if len(methods) != 7 {
		t.Fatalf("methods of the backend's interfaces: %v, want 7", owners)
	}
	found := map[string]int{}
	for _, dir := range []string{".", "../internal/subscription"} {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		var files []*ast.File
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "capture_on.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
		abs, err := filepath.Abs(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&types.Config{Importer: imp}).Check("github.com/dernate/gopcxmlda-server/"+filepath.Base(abs), fset, files, info); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			for _, decl := range f.Decls {
				fn, _ := decl.(*ast.FuncDecl)
				ast.Inspect(decl, func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					if !ok || info.Selections[sel] == nil || info.Selections[sel].Kind() == types.FieldVal {
						return true
					}
					method, ok := info.Selections[sel].Obj().(*types.Func)
					want := methods[sel.Sel.Name]
					// Identical ignores the receiver.
					if !ok || want == nil || !types.Identical(method.Type(), want.Type()) {
						return true
					}
					where := "(package level)"
					if fn != nil {
						where = fn.Name.Name
					}
					file := fset.Position(sel.Pos()).Filename
					found[filepath.Base(filepath.Dir(filepath.Join(abs, filepath.Base(file))))+"/"+filepath.Base(file)+" "+where+" "+owners[sel.Sel.Name]+"."+sel.Sel.Name]++
					return true
				})
			}
		}
	}
	var got []string
	for _, site := range slices.Sorted(maps.Keys(found)) {
		for range found[site] {
			got = append(got, site)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls of the backend:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
