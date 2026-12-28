package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/capture"
)

func TestClassify(t *testing.T) {
	const ns11, ns12 = "http://schemas.xmlsoap.org/soap/envelope/", "http://www.w3.org/2003/05/soap-envelope"
	for name, tc := range map[string]struct {
		in         string
		soap, kind string // both "" for an error
	}{
		"1.1":            {`<e:Envelope xmlns:e="` + ns11 + `"><e:Header><Read/></e:Header><e:Body><Reply/></e:Body></e:Envelope>`, soap11, "Reply"},
		"1.2":            {`<Envelope xmlns="` + ns12 + `"><Body><Fault/></Body></Envelope>`, soap12, "Fault"},
		"empty Body":     {`<Envelope xmlns="` + ns12 + `"><Body/></Envelope>`, soap12, "(empty Body)"},
		"no namespace":   {`<Envelope><Body/></Envelope>`, "", ""},
		"other root":     {`<Read xmlns="` + ns11 + `"/>`, "", ""},
		"empty":          {``, "", ""},
		"text":           {`method not allowed`, "", ""},
		"broken in Body": {`<Envelope xmlns="` + ns11 + `"><Body></Envelope>`, "", ""},
	} {
		path := filepath.Join(t.TempDir(), "doc")
		if err := os.WriteFile(path, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		doc, err := classify(path)
		if (err != nil) != (tc.soap == "") || err == nil && (doc.soap != tc.soap || doc.kind != tc.kind) {
			t.Errorf("%s: %+v, %v", name, doc, err)
		}
	}
}

func TestReadVerdictsWantsOneForEachDocument(t *testing.T) {
	const about = "some.xsd:24: warning : Skipping import\n"
	for name, tc := range map[string]struct {
		output  string
		want    string // verdict on b
		refused int
		err     bool
	}{
		"valid":              {output: about + "/a validates\n/b validates\n"},
		"invalid":            {output: "/a validates\n/b:7: not allowed\n/b fails to validate\n", want: "7: not allowed", refused: 1},
		"not well-formed":    {output: "/b:1: parser error : Extra content\n<x/><y/>\n    ^\n/a validates\n", want: "1: parser error : Extra content", refused: 1},
		"silence":            {output: about + "/a validates\n", err: true},
		"nothing":            {err: true},
		"valid with a doubt": {output: "/a validates\n/b:7: hm\n/b validates\n", want: "7: hm"},
	} {
		got := map[string]string{}
		refused, err := readVerdicts(tc.output, []string{"/a", "/b"}, got)
		if (err != nil) != tc.err || !tc.err && (got["/b"] != tc.want || got["/a"] != "" || refused != tc.refused) {
			t.Errorf("%s: %q, %d refused, %v", name, got, refused, err)
		}
	}
}

func TestMissingWantsEveryOperation(t *testing.T) {
	r := &report{soap: map[string]*count{}}
	for _, kind := range append(replies(), "Fault") {
		r.soap[soap11+" "+kind] = &count{responses: 1, distinct: 1, valid: 1}
	}
	if m := r.missing([]string{soap11}); len(m) > 0 {
		t.Errorf("missing: %v", m)
	}
	r.soap[soap11+" ReadResponse"].valid = 0
	delete(r.soap, soap11+" WriteResponse")
	if m := strings.Join(r.missing([]string{soap11}), ", "); m != "SOAP 1.1 ReadResponse, SOAP 1.1 WriteResponse" {
		t.Errorf("missing: %q", m)
	}
	if m := r.missing([]string{soap12}); len(m) != 9 {
		t.Errorf("missing of SOAP 1.2: %q", m)
	}
}

func TestLedgerCoversNothingElse(t *testing.T) {
	fail := func(message string, tests ...string) failure {
		f := failure{message: message}
		for _, t := range tests {
			f.records = append(f.records, capture.Record{Test: "example.org/m/" + t})
		}
		return f
	}
	findings := []finding{
		{name: "nil", message: regexp.MustCompile("nillable$"), tests: []string{"p.TestA", "p.TestB"}},
		{name: "type", message: regexp.MustCompile("type$"), tests: []string{"p.TestB"}},
	}
	l := newLedger(findings)
	for name, f := range map[string]failure{
		"another message":            fail("1: not nillable\n1: attribute", "p.TestA"),
		"another test":               fail("1: not nillable", "p.TestA", "p.TestC"),
		"another test's finding":     fail("1: not nillable\n1: type", "p.TestA"),
		"same name in other package": fail("1: not nillable", "q.TestA"),
	} {
		if l.covers(f) {
			t.Errorf("%s: covered", name)
		}
	}
	if got, want := l.unused(), []string{"nil: p.TestA", "nil: p.TestB", "type: p.TestB"}; !slices.Equal(got, want) {
		t.Errorf("unused %q, want %q", got, want)
	}
	if !l.covers(fail("1: not nillable\n7: type", "p.TestB")) || !l.covers(fail("1: not nillable", "p.TestA")) {
		t.Error("known findings are not covered")
	}
	if got := l.unused(); len(got) > 0 {
		t.Errorf("unused %q", got)
	}
}

func TestLedgerPrintsDefectsApart(t *testing.T) {
	l := newLedger([]finding{
		{name: "allowed", message: regexp.MustCompile("type$"), tests: []string{"p.TestA"}},
		{name: "wrong", defect: true, message: regexp.MustCompile("name$"), tests: []string{"p.TestB"}},
	})
	for _, f := range []failure{
		{message: "1: type", kind: "k", records: []capture.Record{{Test: "m/p.TestA"}}},
		{message: "2: type", kind: "k", records: []capture.Record{{Test: "m/p.TestA"}}},
		{message: "1: name", kind: "k", records: []capture.Record{{Test: "m/p.TestB"}}},
	} {
		if !l.covers(f) {
			t.Fatalf("%q is not covered", f.message)
		}
	}
	var out strings.Builder
	l.print(&out)
	permitted, defects, ok := strings.Cut(out.String(), "KNOWN DEFECT, to be fixed, see hardening list: 1 different responses\n")
	if !ok || !strings.Contains(permitted, "permitted by the specification: 2 different responses\n  allowed, 2") ||
		strings.Contains(permitted, "wrong") || !strings.Contains(defects, "  wrong, 1") || strings.Contains(defects, "allowed") {
		t.Errorf("the two kinds are not printed apart:\n%s", out.String())
	}
}
