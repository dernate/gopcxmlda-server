package soap

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzEnvelope: the envelope of an arbitrary document is refused or read. A
// Fault read from it, written and read again, has the same code, text and
// detail.
func FuzzEnvelope(f *testing.F) {
	for _, dir := range []string{"requests", "responses", "faults", "golden"} {
		files, err := filepath.Glob(filepath.Join("../../testdata", dir, "*.xml"))
		if err != nil {
			f.Fatal(err)
		}
		for _, name := range files {
			raw, err := os.ReadFile(name)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(raw)
		}
	}
	for _, s := range []string{
		`<Envelope><Header><h mustUnderstand="1"/></Header><Body/></Envelope>`,
		`<e:Envelope xmlns:e="` + NS11 + `"><e:Header><h e:mustUnderstand="1" e:actor="urn:x"/></e:Header><e:Body/></e:Envelope>`,
		`<e:Envelope xmlns:e="` + NS12 + `"><e:Body><e:Fault><e:Code><e:Value>e:Sender</e:Value><e:Subcode><e:Value xmlns:o="urn:o">o:E</e:Value></e:Subcode></e:Code><e:Reason><e:Text xml:lang="en">r</e:Text></e:Reason><e:Detail><d/></e:Detail></e:Fault></e:Body></e:Envelope>`,
		`<e:Envelope xmlns:e="` + NS11 + `"><e:Body><e:Fault><faultcode xmlns:o="urn:o">o:E_FAIL</faultcode><faultstring>s</faultstring><faultactor>a</faultactor><detail><d xmlns="urn:d">x</d></detail></e:Fault></e:Body></e:Envelope>`,
		`<Envelope><Body/><Body/></Envelope>`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var env Envelope[struct{}]
		if xml.Unmarshal(raw, &env) != nil {
			return
		}
		if h := env.Header; h != nil {
			for _, b := range h.Blocks {
				_, _ = b.ForUltimateReceiver(), b.MustUnderstand()
			}
		}
		fault := env.Body.Fault
		if fault == nil {
			return
		}
		_ = fault.Error()
		// Marked before it is written: what reading replaced by something
		// of its own would otherwise be replaced both times, and compare.
		marked := *fault
		marked.Text += " &<marked"
		marked.Detail += "<marked/>"
		if marked.Code.Local != "" {
			marked.Code.Local += "-marked"
			marked.Code.Space = "urn:marked"
		}
		for _, v := range []Version{Version11, Version12} {
			for _, in := range []Fault{fault.WithVersion(v), marked.WithVersion(v)} {
				out, err := xml.Marshal(Envelope[struct{}]{Version: v, Body: Body[struct{}]{Fault: &in}})
				if err != nil {
					t.Fatalf("a Fault that was read cannot be written as %v: %v\n%+v", v, err, in)
				}
				var back Envelope[struct{}]
				if err := xml.Unmarshal(out, &back); err != nil || back.Body.Fault == nil {
					t.Fatalf("the written Fault is not read: %v\n%s", err, out)
				}
				got := back.Body.Fault
				if got.Text != in.Text || got.Detail != in.Detail || !sameCode(v, in, got.Code) {
					t.Errorf("%v: wrote code %+v, text %q, detail %q; read %+v, %q, %q\n%s",
						v, in.Code, in.Text, in.Detail, got.Code, got.Text, got.Detail, out)
				}
			}
		}
	})
}

// sameCode reports whether read is the code of in, written as version v.
// SOAP 1.2 has names of its own for the codes of SOAP, and a class for a
// fault without a code.
func sameCode(v Version, in Fault, read QName) bool {
	if v == Version12 {
		if in.Code.Space == NS11 || in.Code.Space == NS12 {
			if name := soap12CodeName(in.Code.Local); name != "" {
				return strings.HasSuffix(read.Local, name)
			}
		}
		if in.Code.Local == "" {
			return strings.HasSuffix(read.Local, "Sender") || strings.HasSuffix(read.Local, "Receiver")
		}
	}
	return read == in.Code
}
