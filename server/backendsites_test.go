package server

import (
	"go/ast"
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

// TestBackendCalls_EverySite lists the places that call a method of one of
// package backend's interfaces. Each has to take a slot of
// Config.MaxConcurrentBackendCalls: add a place here only if it does, by
// observeBackend, callBackend (createCall, readForPoll) or a ticket of its own.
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
	imp := importer.ForCompiler(fset, "source", nil)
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
					s := info.Selections[sel]
					recv, ok := s.Recv().(*types.Named)
					if !ok || !types.IsInterface(recv) || recv.Obj().Pkg() == nil || !strings.HasSuffix(recv.Obj().Pkg().Path(), "/backend") {
						return true
					}
					where := "(package level)"
					if fn != nil {
						where = fn.Name.Name
					}
					file := fset.Position(sel.Pos()).Filename
					found[filepath.Base(filepath.Dir(filepath.Join(abs, filepath.Base(file))))+"/"+filepath.Base(file)+" "+where+" "+recv.Obj().Name()+"."+sel.Sel.Name]++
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
