// Command schemacheck runs the tests of the root module and of
// test/clientintegration, records every response the server gives in them,
// and has xmllint validate each one against the schema of the OPC XML-DA
// specification (testdata/schema). From the repository root:
//
//	go run ./internal/schemacheck
//
// It fails if a response is invalid for another reason than those listed in
// known.go, if a test fails, if xmllint is missing or accepts a document
// known to be invalid, if a response is neither SOAP with a reply or a fault in
// it nor of a kind listed in check.go, and if one of the eight operations got
// no valid reply at all. Among the tests are those of this package that compare the library's
// idea of a valid value with that of xmllint (literals_test.go).
//
// It is a command, not a test, because it has to run the tests of several
// packages and of another module, built with the tag that makes package
// server record its responses. An ordinary go test neither needs xmllint
// nor records anything.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/capture"
)

// modules are the directories with the tests to run, and the SOAP versions in
// which their tests get a reply of every operation and a fault. Those of
// test/dockerintegration have the server in a container, where its
// responses cannot be recorded.
var modules = []struct {
	dir      string
	versions []string
}{
	{".", []string{soap11, soap12}},
	{"test/clientintegration", []string{soap11}},
}

func main() {
	keep := flag.String("dir", "", "keep the recorded requests and responses in this directory, which must be empty or not exist")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Stdout, *keep); err != nil {
		fmt.Fprintln(os.Stderr, "schemacheck: FAIL:", err)
		stop()
		os.Exit(1)
	}
	fmt.Println("schemacheck: PASS")
}

func run(ctx context.Context, out io.Writer, dir string) (err error) {
	if _, err := os.Stat("testdata/schema/opcxmlda.xsd"); err != nil {
		return fmt.Errorf("to be run from the root of the repository: %w", err)
	}
	if _, err := exec.LookPath("xmllint"); err != nil {
		return fmt.Errorf("xmllint is needed (package libxml2-utils in Debian and Ubuntu): %w", err)
	}
	if err := selfTest(ctx, "testdata/schema/selftest"); err != nil {
		return fmt.Errorf("the validation itself does not work: %w", err)
	}

	if dir == "" {
		if dir, err = os.MkdirTemp("", "schemacheck-"); err != nil {
			return err
		}
		defer func() {
			if rmErr := os.RemoveAll(dir); err == nil {
				err = rmErr
			}
		}()
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if entries, err := os.ReadDir(dir); err != nil {
		return err
	} else if len(entries) > 0 {
		return fmt.Errorf("%s is not empty", dir)
	}

	var problems []string
	findings := newLedger(known)
	for i, module := range modules {
		start := time.Now()
		captured := filepath.Join(dir, fmt.Sprintf("module%d", i))
		if err := os.Mkdir(captured, 0o700); err != nil {
			return err
		}
		fmt.Fprintf(out, "== tests of module %s\n", module.dir)
		// -count=1: a cached result would record nothing.
		cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-tags="+capture.Tag, "./...")
		cmd.Dir = module.dir
		cmd.Env = append(os.Environ(), capture.DirEnv+"="+captured)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Run(); err != nil {
			problems = append(problems, fmt.Sprintf("the tests of module %s failed (%v)", module.dir, err))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tested := time.Since(start)

		start = time.Now()
		rep, err := check(ctx, captured, findings)
		if err != nil {
			return err
		}
		rep.print(out)
		fmt.Fprintf(out, "   %v for the tests, %v for the validation\n",
			tested.Round(time.Second), time.Since(start).Round(100*time.Millisecond))
		if n := len(rep.invalid); n > 0 {
			problems = append(problems, fmt.Sprintf("%d different responses in the tests of module %s are invalid", n, module.dir))
		}
		if missing := rep.missing(module.versions); len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("the tests of module %s got no valid %s",
				module.dir, strings.Join(missing, ", ")))
		}
	}
	findings.print(out)
	if unused := findings.unused(); len(unused) > 0 {
		problems = append(problems, "these known findings did not occur, remove them from known.go: "+strings.Join(unused, ", "))
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// selfTest validates the documents of dir, whose names begin with "valid-",
// "invalid-" or "refused-". An invalid one, which xmllint has to refuse,
// differs from a valid one in one respect. A refused one is what xmllint
// accepts and check has to refuse nevertheless (wrongContent).
func selfTest(ctx context.Context, dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.xml"))
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var docs []document
	for _, name := range files {
		doc, err := classify(name)
		if err != nil {
			return err
		}
		docs = append(docs, doc)
	}
	verdicts, err := validate(ctx, docs)
	if err != nil {
		return err
	}
	for _, doc := range docs {
		base := filepath.Base(doc.path)
		refused := strings.HasPrefix(base, "refused-")
		want := refused || strings.HasPrefix(base, "valid-")
		if got := verdicts[doc.path]; (got == "") != want {
			return fmt.Errorf("%s: valid is %v, should be %v %s", doc.path, got == "", want, got)
		}
		if want && (wrongContent(doc.kind) != "") != refused {
			return fmt.Errorf("%s: a Body with %q is refused: %v, should be %v", doc.path, doc.kind, !refused, refused)
		}
		if !refused {
			seen[fmt.Sprintf("%s %v", doc.soap, want)] = true
		}
	}
	if len(seen) != 4 {
		return fmt.Errorf("%s needs valid and invalid documents of both SOAP versions, has %v", dir, seen)
	}
	return nil
}

// operations are the names of the specification's operations.
var operations = []string{"GetStatus", "Read", "Write", "Browse", "GetProperties",
	"Subscribe", "SubscriptionPolledRefresh", "SubscriptionCancel"}

// missing returns the kinds of responses without a valid example.
func (r *report) missing(versions []string) []string {
	var out []string
	for _, version := range versions {
		for _, kind := range append(replies(), "Fault") {
			if c := r.soap[version+" "+kind]; c == nil || c.valid == 0 {
				out = append(out, version+" "+kind)
			}
		}
	}
	return out
}

func replies() []string {
	out := slices.Clone(operations)
	for i := range out {
		out[i] += "Response"
	}
	return out
}
