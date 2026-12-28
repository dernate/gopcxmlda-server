package soap

import (
	"encoding/xml"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The SOAP 1.2 half of this package is reached from the server layer, so
// it was covered only as a side effect of a handler test. These exercise
// it directly: the version mapping, the fault shape, and the header
// inspection that decides whether a request can be served at all.

func TestVersion_NSAndContentType(t *testing.T) {
	for _, tc := range []struct {
		v         Version
		ns        string
		mediaType string
	}{
		{Version11, NS11, "text/xml"},
		{Version12, NS12, "application/soap+xml"},
		{Version(99), NS11, "text/xml"}, // anything unknown is 1.1, the version OPC XML-DA is defined over
	} {
		if got := tc.v.NS(); got != tc.ns {
			t.Errorf("Version(%d).NS() = %q, want %q", tc.v, got, tc.ns)
		}
		if got := tc.v.ContentType(); !strings.HasPrefix(got, tc.mediaType) {
			t.Errorf("Version(%d).ContentType() = %q, want it to start with %q", tc.v, got, tc.mediaType)
		}
		if got := tc.v.ContentType(); !strings.Contains(got, "charset=utf-8") {
			t.Errorf("Version(%d).ContentType() = %q, want a charset", tc.v, got)
		}
	}
}

func TestVersionOf(t *testing.T) {
	for ns, want := range map[string]Version{
		NS11:                 Version11,
		NS12:                 Version12,
		"":                   Version11,
		"urn:something-else": Version11, // this package rejects none over its namespace
	} {
		if got := VersionOf(ns); got != want {
			t.Errorf("VersionOf(%q) = %v, want %v", ns, got, want)
		}
	}
}

// TestFault_MarshalsInBothVersions pins that the two fault shapes are
// genuinely different documents, not the same one with a different
// namespace. A SOAP 1.2 stack handed 1.1's faultcode/faultstring discards
// the reply — losing the very error code the fault existed to convey.
func TestFault_MarshalsInBothVersions(t *testing.T) {
	f := Fault{
		Code: QName{Space: "http://opcfoundation.org/webservices/XMLDA/1.0/", Local: "E_TIMEDOUT"},
		Text: "the operation timed out",
	}

	out11, err := xml.Marshal(f.WithVersion(Version11))
	if err != nil {
		t.Fatalf("marshaling a 1.1 fault: %v", err)
	}
	for _, want := range []string{"<faultcode", "<faultstring>", "E_TIMEDOUT"} {
		if !strings.Contains(string(out11), want) {
			t.Errorf("the 1.1 fault does not contain %q:\n%s", want, out11)
		}
	}

	out12, err := xml.Marshal(f.WithVersion(Version12))
	if err != nil {
		t.Fatalf("marshaling a 1.2 fault: %v", err)
	}
	for _, want := range []string{"Code", "Value", "Reason", "Text", "E_TIMEDOUT"} {
		if !strings.Contains(string(out12), want) {
			t.Errorf("the 1.2 fault does not contain %q:\n%s", want, out12)
		}
	}
	if strings.Contains(string(out12), "<faultcode") {
		t.Errorf("the 1.2 fault uses 1.1's element names:\n%s", out12)
	}
	// A vendor/OPC code keeps its own namespace in either version.
	if !strings.Contains(string(out12), "opcfoundation.org") {
		t.Errorf("the 1.2 fault lost the code's namespace:\n%s", out12)
	}
	for _, out := range [][]byte{out11, out12} {
		if err := xml.Unmarshal(out, new(struct{})); err != nil {
			t.Errorf("emitted fault is not well-formed: %v\n%s", err, out)
		}
	}
}

// TestSoap12CodeName pins the two codes SOAP renamed between versions.
// Emitting "Client" into a 1.2 envelope names a code that version does
// not define.
func TestSoap12CodeName(t *testing.T) {
	for in, want := range map[string]string{
		"Client":          "Sender",
		"Server":          "Receiver",
		"MustUnderstand":  "MustUnderstand",
		"VersionMismatch": "VersionMismatch",
		"Sender":          "Sender",
		"Client.Login":    "", // SOAP 1.1 allows this (§4.4), 1.2 does not
	} {
		if got := soap12CodeName(in); got != want {
			t.Errorf("soap12CodeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFault_SOAPDefinedCodeIsRewrittenIn12 is the end of that thread: a
// Client fault must go out as SOAP-ENV:Sender in a 1.2 document.
func TestFault_SOAPDefinedCodeIsRewrittenIn12(t *testing.T) {
	f := Fault{Code: QName{Space: NS11, Local: "Client"}, Text: "malformed request"}
	out, err := xml.Marshal(f.WithVersion(Version12))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), "Sender") {
		t.Errorf("a Client fault was not renamed to Sender for SOAP 1.2:\n%s", out)
	}
}

// TestFault_DetailIsEscapedWhenItIsNotAFragment pins the fix for a field
// whose doc comment said "text" while MarshalXML wrote it as raw XML. A
// captured fragment must survive a round trip verbatim; a hand-built
// message containing & or < must not produce a document no parser accepts
// — in the one response whose entire job is to carry an error.
func TestFault_DetailIsEscapedWhenItIsNotAFragment(t *testing.T) {
	for _, tc := range []struct {
		name     string
		detail   string
		verbatim bool
	}{
		{"well-formed fragment is preserved", `<MyAppException code="7"><at>pump</at></MyAppException>`, true},
		{"plain text is escaped", `value < 3 && flag == "on"`, false},
		{"unbalanced markup is escaped", `<open>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Fault{Code: QName{Space: NS11, Local: "Server"}, Text: "x", Detail: tc.detail}
			out, err := xml.Marshal(f)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			// Whatever the input, the result has to parse.
			if err := xml.Unmarshal(out, new(struct{})); err != nil {
				t.Fatalf("emitted fault is not well-formed: %v\n%s", err, out)
			}
			if tc.verbatim && !strings.Contains(string(out), tc.detail) {
				t.Errorf("a well-formed detail fragment was not preserved verbatim:\n%s", out)
			}
			if !tc.verbatim && strings.Contains(string(out), tc.detail) {
				t.Errorf("plain-text detail was written as raw markup:\n%s", out)
			}
		})
	}
}

// TestHeaderBlock_MustUnderstand pins both spellings SOAP allows and the
// values that do NOT mean true — a header flagged "0" must not be
// mistaken for one the server has to honor.
func TestHeaderBlock_MustUnderstand(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block HeaderBlock
		want  bool
	}{
		{"1.1 spelling", HeaderBlock{MustUnderstand11: "1"}, true},
		{"1.2 spelling", HeaderBlock{MustUnderstand12: "true"}, true},
		{"1.2 uppercase", HeaderBlock{MustUnderstand12: "TRUE"}, true},
		{"surrounding space", HeaderBlock{MustUnderstand11: " 1 "}, true},
		{"explicitly off", HeaderBlock{MustUnderstand11: "0"}, false},
		{"false", HeaderBlock{MustUnderstand12: "false"}, false},
		{"absent", HeaderBlock{}, false},
	} {
		if got := tc.block.MustUnderstand(); got != tc.want {
			t.Errorf("%s: MustUnderstand() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestEnvelope_MustUnderstandRejection walks the whole path: a header
// block the server cannot honor must stop the request, and one without
// the flag must not.
func TestEnvelope_MustUnderstandRejection(t *testing.T) {
	decode := func(header string) error {
		doc := `<SOAP-ENV:Envelope xmlns:SOAP-ENV="` + NS11 + `">` + header +
			`<SOAP-ENV:Body><DummyResponse xmlns="urn:x" Foo="a"/></SOAP-ENV:Body></SOAP-ENV:Envelope>`
		var env Envelope[dummyContent]
		return xml.Unmarshal([]byte(doc), &env)
	}

	err := decode(`<SOAP-ENV:Header><t:Auth xmlns:t="urn:sec" SOAP-ENV:mustUnderstand="1">s</t:Auth></SOAP-ENV:Header>`)
	var mu *MustUnderstandError
	if err == nil {
		t.Fatal("a mustUnderstand header block was accepted")
	}
	// errors.As, not a type assertion: checkMustUnderstand's error
	// travels back up through Envelope.UnmarshalXML, which is free to
	// wrap it, and a bare assertion would start failing silently the
	// day it does.
	if !errors.As(err, &mu) {
		t.Fatalf("got %T (%v), want *MustUnderstandError", err, err)
	}
	if len(mu.Blocks) != 1 || !strings.Contains(mu.Blocks[0], "Auth") {
		t.Errorf("the error does not name the offending block: %v", mu.Blocks)
	}
	if !strings.Contains(mu.Error(), "Auth") {
		t.Errorf("Error() does not name the block: %q", mu.Error())
	}

	if err := decode(`<SOAP-ENV:Header><t:Hint xmlns:t="urn:x">fyi</t:Hint></SOAP-ENV:Header>`); err != nil {
		t.Errorf("an unflagged header block was rejected: %v", err)
	}
	if err := decode(``); err != nil {
		t.Errorf("an envelope with no header at all was rejected: %v", err)
	}
}

// TestFault_12CodeStructure pins where a code goes in SOAP 1.2: Code/Value is
// one of the codes SOAP defines, as in the captured
// testdata/faults/fault_soap12_invalid_datetime.response.xml, and any other
// code is its Subcode (Part 1, §5.4.1).
func TestFault_12CodeStructure(t *testing.T) {
	const opc = "http://opcfoundation.org/webservices/XMLDA/1.0/"
	for _, tc := range []struct {
		code           QName
		sender         bool
		value, subcode string
	}{
		{QName{opc, "E_FAIL"}, false, "SOAP-ENV:Receiver", "q0:E_FAIL"},
		{QName{opc, "E_NOSUBSCRIPTION"}, true, "SOAP-ENV:Sender", "q0:E_NOSUBSCRIPTION"},
		{QName{"", "Vendor"}, false, "SOAP-ENV:Receiver", "Vendor"},
		{QName{}, false, "SOAP-ENV:Receiver", ""},
		{QName{}, true, "SOAP-ENV:Sender", ""},
		{QName{NS11, "Client"}, false, "SOAP-ENV:Sender", ""},
		{QName{NS11, "Server"}, true, "SOAP-ENV:Receiver", ""},
		{QName{NS12, "MustUnderstand"}, false, "SOAP-ENV:MustUnderstand", ""},
		{QName{NS11, "Client.Login"}, false, "SOAP-ENV:Sender", "q0:Client.Login"},
		{QName{NS11, "Server.Memory"}, false, "SOAP-ENV:Receiver", "q0:Server.Memory"},
	} {
		f := Fault{Code: tc.code, Sender: tc.sender, Text: "x"}
		out, err := xml.Marshal(Envelope[struct{}]{Version: Version12, Body: Body[struct{}]{Fault: &f}})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Value   string `xml:"Body>Fault>Code>Value"`
			Subcode string `xml:"Body>Fault>Code>Subcode>Value"`
		}
		if err := xml.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.Value != tc.value || got.Subcode != tc.subcode {
			t.Errorf("%v: Value %q, Subcode %q; want %q, %q\n%s", tc.code, got.Value, got.Subcode, tc.value, tc.subcode, out)
		}
		var back Envelope[struct{}]
		if err := xml.Unmarshal(out, &back); err != nil {
			t.Fatal(err)
		}
		if tc.code.Space == opc && back.Body.Fault.Code != tc.code {
			t.Errorf("%v reads back as %v", tc.code, back.Body.Fault.Code)
		}

		// Sender is of no consequence in SOAP 1.1.
		with, err := xml.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		f.Sender = !f.Sender
		if without, err := xml.Marshal(f); err != nil || string(with) != string(without) {
			t.Errorf("%v: the SOAP 1.1 fault depends on Sender: %s, %s, %v", tc.code, with, without, err)
		}
	}
}

// TestFault_12CodeInValueIsRead: earlier versions of this library, and other
// servers, put the application's code into Code/Value itself.
func TestFault_12CodeInValueIsRead(t *testing.T) {
	const doc = `<e:Envelope xmlns:e="` + NS12 + `"><e:Body><e:Fault><e:Code><e:Value xmlns:q0="urn:opc">q0:E_BUSY</e:Value></e:Code>` +
		`<e:Reason><e:Text xml:lang="en">busy</e:Text></e:Reason></e:Fault></e:Body></e:Envelope>`
	var env Envelope[struct{}]
	if err := xml.Unmarshal([]byte(doc), &env); err != nil {
		t.Fatal(err)
	}
	if f := env.Body.Fault; f == nil || f.Code != (QName{"urn:opc", "E_BUSY"}) || f.Text != "busy" {
		t.Errorf("read as %+v", f)
	}
}

// TestFault_12NotUnderstood: a MustUnderstand fault names the header blocks it
// is about in header blocks of its own (SOAP 1.2 Part 1, §5.4.8).
func TestFault_12NotUnderstood(t *testing.T) {
	encode := func(version Version, names ...QName) string {
		t.Helper()
		f := &Fault{Code: QName{NS11, "MustUnderstand"}, Text: "x"}
		if names != nil {
			f.NotUnderstood = &MustUnderstandError{Names: names}
		}
		out, err := xml.Marshal(Envelope[struct{}]{Version: version, Body: Body[struct{}]{Fault: f}})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	blocks := func(doc string) string {
		_, rest, _ := strings.Cut(doc, "<SOAP-ENV:Header>")
		inner, _, _ := strings.Cut(rest, "</SOAP-ENV:Header>")
		return inner
	}

	names := []QName{{"urn:a", "x"}, {"urn:b&c", "y"}, {"urn:a", "x"}, {"", "z"}}
	const want = `<SOAP-ENV:NotUnderstood xmlns:h="urn:a" qname="h:x"></SOAP-ENV:NotUnderstood>` +
		`<SOAP-ENV:NotUnderstood xmlns:h="urn:b&amp;c" qname="h:y"></SOAP-ENV:NotUnderstood>` +
		`<SOAP-ENV:NotUnderstood qname="z"></SOAP-ENV:NotUnderstood>`
	if got := blocks(encode(Version12, names...)); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := blocks(encode(Version12)); got != "" {
		t.Errorf("without names: %s", got)
	}
	if with, without := encode(Version11, names...), encode(Version11); with != without {
		t.Errorf("the SOAP 1.1 fault has changed:\n%s\n%s", with, without)
	}

	// A namespace that the request has once is in the reply for each block.
	many := make([]QName, 10_000)
	for i := range many {
		many[i] = QName{strings.Repeat("n", 1000), "b" + strconv.Itoa(i)}
	}
	if got := encode(Version12, many...); len(got) > 10_000 || !strings.Contains(got, `qname="h:b0"`) {
		t.Errorf("%d bytes for a fault about %d blocks", len(got), len(many))
	}
}
