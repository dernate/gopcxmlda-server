//go:build gopcxmlda_capture

// These tests need xmllint, so they have the tag with which the command runs
// the tests: there it is needed anyway, and without it they fail.

package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

const (
	bracketsInQuery  = `query = *uric, and "[" and "]" are among uric (RFC 2396, §3.4; RFC 2732, §3)`
	bracketsInOpaque = `opaque_part = uric_no_slash *uric, and "[" and "]" are among uric (RFC 2396, §3; RFC 2732, §3)`
)

// disputed are the contents, after the name of the type, about which libxml2 is
// of another opinion than XML Schema Part 2, second edition, and the library.
// For xmllint a reply with one that the library passes on is invalid.
var disputed = map[string]string{
	// "The value of whiteSpace is collapse and cannot be changed" for all
	// types that are not derived from string (§4.3.6).
	"gYear  2026 ":          "whitespace is collapsed",
	"gYearMonth  2026-01\n": "whitespace is collapsed",
	"gMonthDay  --01-01 ":   "whitespace is collapsed",
	"gDay  ---01 ":          "whitespace is collapsed",
	"gMonth  --01 ":         "whitespace is collapsed",

	"date  2026-01-01 ":                "whitespace is collapsed",
	"dateTime  2026-01-01T00:00:00Z\n": "whitespace is collapsed",
	"time  12:00:00Z ":                 "whitespace is collapsed",
	"duration  P1D ":                   "whitespace is collapsed",
	"float \n-INF ":                    "whitespace is collapsed",
	"double \n-INF ":                   "whitespace is collapsed",

	// "The exponent must be an integer", and is left out only together with
	// the E.
	"float 1e":   "an E is followed by an exponent (§3.2.4.1)",
	"float 1e+":  "an E is followed by an exponent (§3.2.4.1)",
	"double 1e":  "an E is followed by an exponent (§3.2.5.1)",
	"double 1e+": "an E is followed by an exponent (§3.2.5.1)",

	"base64Binary \u00a0AQ==": "there can be whitespace, of which this is none (§3.2.16)",
	"base64Binary AQ\u2009==": "there can be whitespace, of which this is none (§3.2.16)",

	// The second edition describes the seconds in words only. XML Schema 1.1
	// Part 2, §3.3.6.2, has the pattern: [0-9]+(\.[0-9]+)?S.
	"duration PT1.S": "a decimal point has digits on both sides",
	"duration PT.5S": "a decimal point has digits on both sides",

	"gYear 99999999999999999999": "years have no upper limit (§3.2.7), libxml2's do",

	"NMTOKENS ":  "a list of NMTOKENs is of non-zero length (§3.3.5)",
	"NMTOKENS  ": "a list of NMTOKENs is of non-zero length (§3.3.5)",

	// An authority need not be a host and a port: reg_name may have : and @
	// (RFC 2396, §3.2.1, which §3.2.17 refers to). And a port may be empty.
	"anyURI http://a.example:/":  "port = *digit (RFC 2396, §3.2.2)",
	"anyURI http://a.example:b/": "reg_name (RFC 2396, §3.2.1)",
	"anyURI http://a@b@c/":       "reg_name (RFC 2396, §3.2.1)",

	// libxml2 takes them for a mistake everywhere but in an authority.
	"anyURI http://h/?a[0]=1":    bracketsInQuery,
	"anyURI a?[b]":               bracketsInQuery,
	"anyURI ?[":                  bracketsInQuery,
	"anyURI http://[::1]/a?b[c]": bracketsInQuery,
	"anyURI mailto:a[b]":         bracketsInOpaque,
	"anyURI urn:a]":              bracketsInOpaque,

	"duration P99999999999999999999Y": "the numbers have no upper limit (§3.2.6.1), libxml2's do",
}

// value is the start tag for a value in a document of ours.
const value = `<Value xmlns:opc="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + wire.XSINamespace + `" xsi:type="%s">%s</Value>`

// written is a reply in which one item has the given <Value>.
func written(content string) []byte {
	return fmt.Appendf(nil, `<e:Envelope xmlns:e="http://schemas.xmlsoap.org/soap/envelope/"><e:Body><ReadResponse xmlns="%s">`+
		`<ReadResult RcvTime="2026-03-04T09:30:00Z" ReplyTime="2026-03-04T09:30:00Z" ServerState="running"/>`+
		`<RItemList><Items>%s</Items></RItemList></ReadResponse></e:Body></e:Envelope>`, xmlda.Namespace, content)
}

// encoded are the replies in which the library sends v: as the value of an
// item and of the elements of an array in SOAP 1.1, and of a property in 1.2.
func encoded(t *testing.T, v xmlda.Value) [][]byte {
	t.Helper()
	now := time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC)
	base := wire.ReplyBase{RcvTime: now, ReplyTime: now, ServerState: xmlda.ServerStateRunning}
	array := xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{v, v}))
	read := wire.ReadResponse{Result: base, RItemList: wire.ItemValueList{Items: []wire.ItemValue{{Value: &v}, {Value: &array}}}}
	properties := wire.GetPropertiesResponse{Result: base, PropertyLists: []wire.PropertyReplyList{{
		Properties: []wire.ItemProperty{{Name: xmlda.QName{Space: xmlda.Namespace, Local: "value"}, Value: &v}}}}}
	return [][]byte{
		marshal(t, soap.Version11, read), marshal(t, soap.Version12, properties),
	}
}

// marshal does what package server does with a response.
func marshal[T any](t *testing.T, version soap.Version, resp T) []byte {
	t.Helper()
	ns := wire.ResponseNamespaces()
	byPrefix := map[string]string{}
	for uri, prefix := range ns {
		byPrefix[prefix] = uri
	}
	var out bytes.Buffer
	enc := xml.NewEncoder(&out)
	defer wire.DeclareAncestorNamespaces(enc, ns)()
	if err := enc.Encode(soap.Envelope[T]{Version: version, Body: soap.Body[T]{Content: &resp}, ExtraNamespaces: byPrefix}); err != nil {
		t.Fatalf("a value that CheckEncodable accepts cannot be encoded: %v", err)
	}
	return out.Bytes()
}

// lint returns what xmllint says about each document, "" for a valid one.
func lint(t *testing.T, contents [][]byte) []string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir("../..") // the paths of the schemas are from there
	docs := make([]document, len(contents))
	for i, content := range contents {
		path := filepath.Join(dir, fmt.Sprintf("%d.xml", i))
		err := os.WriteFile(path, content, 0o600)
		if err == nil {
			docs[i], err = classify(path)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	verdicts, err := validate(t.Context(), docs)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(docs))
	for i, doc := range docs {
		out[i] = verdicts[doc.path]
	}
	return out
}

// TestLiterals_LibraryAgreesWithXmllint: which contents a value may have, of
// every type that is passed through or understood. Two groups of
// the table are left out of that: those that are unsupported are valid, but
// beyond the range of the Go type; and there are those that are tolerated
// inbound, not schema literals, on which there is no dispute.
func TestLiterals_LibraryAgreesWithXmllint(t *testing.T) {
	data, err := os.ReadFile("../../testdata/literals.json")
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]struct{ Valid, Invalid, Unsupported, Tolerated []string }
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	type row struct {
		name     string
		accepted bool
		apart    bool // the library is not meant to agree
	}
	var rows []row
	var docs [][]byte
	for _, typeName := range slices.Sorted(maps.Keys(table)) {
		literals := table[typeName]
		for _, literal := range slices.Concat(literals.Valid, literals.Invalid, literals.Unsupported, literals.Tolerated) {
			content := fmt.Sprintf(value, "xsd:"+typeName, literal)
			var element wire.ValueElement
			err := wire.Decode([]byte(content), &element)
			v := element.Value
			apart := slices.Contains(literals.Unsupported, literal) || slices.Contains(literals.Tolerated, literal)
			rows = append(rows, row{typeName + " " + literal, err == nil, apart})
			docs = append(docs, written(content))
			if err == nil {
				for _, doc := range encoded(t, v) {
					rows = append(rows, row{typeName + " " + literal, true, false})
					docs = append(docs, doc)
				}
			}
		}
	}
	seen := map[string]bool{}
	for i, verdict := range lint(t, docs) {
		seen[rows[i].name] = true
		if (verdict == "") == (rows[i].accepted != rows[i].apart) {
			continue
		}
		if why := disputed[rows[i].name]; why != "" {
			t.Logf("disputed: %q, accepted by the library is %v: %s", rows[i].name, rows[i].accepted, why)
			continue
		}
		t.Errorf("%q: accepted by the library is %v, xmllint says %q", rows[i].name, rows[i].accepted, verdict)
	}
	for name := range disputed {
		if !seen[name] && !strings.HasPrefix(name, "duration ") {
			t.Errorf("disputed has %q, which the table has not", name)
		}
	}
}

// TestUnderstoodValues_MakeValidReplies: every value of the types which the
// library does understand, if it accepts it, makes a valid reply.
func TestUnderstoodValues_MakeValidReplies(t *testing.T) {
	array := func(elem string, literals ...string) string {
		var sb strings.Builder
		for _, l := range literals {
			fmt.Fprintf(&sb, `<%s xmlns="%s">%s</%[1]s>`, elem, xmlda.Namespace, l)
		}
		return sb.String()
	}
	integers := []string{"0", "-0", "+0", "+1", "007", " 1 ", "\u00a01", "", "1.0", "1e2", "0x1", "1_0", "-1", "99999999999999999999"}
	floats := []string{"NaN", "INF", "-INF", "+INF", "nan", "inf", "Infinity", "1e+06", "1E-45", "1e400", "-0", ".5", "5.", "0x1p-2", "1_0", " 1 ", "", "3.4028236e38"}
	literals := map[string][]string{
		"string":  {"", " a\tb\r\n", "&#13;&#9;", "Grüße €", "&#x10FFFF;", "&lt;&amp;]]&gt;", "&#1;", "\ufffe", "<![CDATA[<]]>", "<a/>"},
		"boolean": {"true", "false", "1", "0", "T", "TRUE", " true ", "yes", ""},
		"float":   floats, "double": floats,
		"decimal": {"1", "210.", ".5", ".", "", "+1.50", "-0", "1e5", "NaN", " 1 ", "\u00a01", "٣", "1,5", strings.Repeat("9", 40) + "." + strings.Repeat("9", 40)},
		"byte":    integers, "short": integers, "int": integers, "long": integers,
		"unsignedByte": integers, "unsignedShort": integers, "unsignedInt": integers, "unsignedLong": integers,
		"base64Binary": {"", "AQ==", "AQ", "AQ=", "AQI=", "AQID", "A Q = =", "AQ==AQ==", "AR==", "-_==", "=", "====", "\u00a0AQ=="},
		"dateTime": {"2026-01-01T00:00:00Z", "2026-01-01T00:00:00", "2026-01-01T24:00:00Z", "2026-01-01T00:00:00.1234567891234Z", "0000-01-01T00:00:00Z",
			"-0044-03-15T00:00:00Z", "12026-01-01T00:00:00Z", "9999-12-31T24:00:00Z", "9999-12-31T23:59:59-14:00", "0001-01-01T00:00:00+14:00", "2026-02-29T00:00:00Z",
			"2026-01-01T00:00:60Z", "2026-01-01T00:00:00+14:01", "2026-01-01T00:00:00+23:59", "2026-01-01T00:00Z", "2026-1-1T0:0:0Z", "2026-01-01T00:00:00,5Z", " 2026-01-01T00:00:00Z ", ""},
		"time": {"00:00:00", "24:00:00", "24:00:01", "23:59:59.999999999999Z", "12:00:00+14:00", "12:00:00+14:01", "12:00:00+23:59", "12:00", "12:00:00,5", "1:00:00", "12:00:60", " 12:00:00Z ", ""},
		"date": {"2026-01-01", "2026-01-01Z", "2026-01-01+14:00", "2026-01-01+14:01", "0000-01-01", "0001-01-01", "-0001-01-01", "12026-01-01", "2026-02-29", "2026-1-1", " 2026-01-01 ", ""},
		"duration": {"P1Y", "-P1Y2M3DT4H5M6.7S", "PT0S", "P", "PT", "-P", "P1YT", "+P1Y", "P1S", "PT1.S", "PT.5S", "P-1Y", "P1.5Y", "P1W", " P1D ", "\u00a0P1D",
			"P99999999999999999999Y", "PT1H1H", "p1y", ""},
		"QName": {"xsd:a", "a", "xml:lang", "nosuch:a", "xsd:", ":a", "xsd:a:b", "xsd:1", " xsd:a ", "", "xmlns:a", "größe"},
	}
	var names []string // of the values in docs
	var docs [][]byte
	accepted := map[string]int{}
	add := func(name string, v xmlda.Value) {
		for _, doc := range encoded(t, v) {
			names = append(names, name)
			docs = append(docs, doc)
		}
	}
	try := func(typeName, content string) {
		var element wire.ValueElement
		if err := wire.Decode(fmt.Appendf(nil, value, typeName, content), &element); err != nil {
			return
		}
		v := element.Value
		accepted[typeName]++
		add(strings.TrimPrefix(typeName, "xsd:")+" "+content, v)
	}
	for _, typeName := range slices.Sorted(maps.Keys(literals)) {
		for _, literal := range literals[typeName] {
			try("xsd:"+typeName, literal)
			if name := "opc:ArrayOf" + strings.ToUpper(typeName[:1]) + typeName[1:]; typeName != "unsignedByte" {
				try(name, array(typeName, literal, literal))
			}
		}
	}
	for _, elem := range []string{"byte", "short", "unsignedShort", "int", "unsignedInt", "long", "unsignedLong", "float", "decimal",
		"double", "boolean", "string", "dateTime", "anyType"} {
		name := "opc:ArrayOf" + strings.ToUpper(elem[:1]) + elem[1:]
		try(name, "")
		try(name, "<"+elem+` xmlns="`+xmlda.Namespace+`" xsi:nil="true"/>`)
		if accepted[name] == 0 {
			t.Errorf("no %s was accepted", name)
		}
	}
	try("opc:OPCQuality", "")
	for typeName := range literals {
		if accepted["xsd:"+typeName] == 0 {
			t.Errorf("no literal of %s was accepted", typeName)
		}
	}

	// What a backend can build, if CheckEncodable accepts it.
	utc := time.UTC
	odd := time.FixedZone("LMT", 53*60+28)
	far := time.FixedZone("far", 15*60*60)
	times := map[string]time.Time{
		"zero":       {},
		"year 0":     time.Date(0, 6, 1, 0, 0, 0, 0, utc),
		"year -1":    time.Date(-1, 6, 1, 0, 0, 0, 0, utc),
		"year 9999":  time.Date(9999, 12, 31, 23, 59, 59, 999999999, utc),
		"year 10000": time.Date(10000, 1, 1, 0, 0, 0, 0, utc),
		"year 1e6":   time.Date(1000000, 1, 1, 0, 0, 0, 0, utc),
		"LMT":        time.Date(2026, 1, 1, 12, 0, 0, 0, odd),
		"LMT year 1": time.Date(1, 1, 1, 0, 0, 0, 0, odd),
		"far zone":   time.Date(2026, 1, 1, 12, 0, 0, 5, far),
		"no zone":    time.Date(2026, 1, 1, 12, 0, 0, 0, xmlda.NoTimezone),
		"+14:00":     time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("", 14*60*60)),
	}
	build := map[string]xmlda.Value{
		"NaN 32": xmlda.NewFloat32(float32(math.NaN())), "INF 32": xmlda.NewFloat32(float32(math.Inf(1))), "-INF 64": xmlda.NewFloat64(math.Inf(-1)),
		"-0": xmlda.NewFloat64(math.Copysign(0, -1)), "max": xmlda.NewFloat64(math.MaxFloat64), "min": xmlda.NewFloat64(math.SmallestNonzeroFloat64),
		"min 32":      xmlda.NewFloat32(math.SmallestNonzeroFloat32),
		"Decimal 1e5": xmlda.NewDecimalValue("1e5"), "Decimal empty": xmlda.NewDecimalValue(""), "Decimal newline": xmlda.NewDecimalValue("1\n"),
		"bytes nil": xmlda.NewBytes(nil), "bytes": xmlda.NewBytes([]byte{0, 1, 2, 255}),
		"string \\x01": xmlda.NewString("\x01"), "string not UTF-8": xmlda.NewString("\xff"), "string CR": xmlda.NewString("\r\n\t"),
		"QName without namespace": xmlda.NewQNameValue(xmlda.QName{Local: "a"}), "QName empty": xmlda.NewQNameValue(xmlda.QName{}),
		"QName xml": xmlda.NewQNameValue(xmlda.QName{Space: "http://www.w3.org/XML/1998/namespace", Local: "lang"}),
		"QName":     xmlda.NewQNameValue(xmlda.QName{Space: "urn:a", Local: "a"}), "QName colon": xmlda.NewQNameValue(xmlda.QName{Space: "urn:a", Local: "a:b"}),
		"QName xmlns": xmlda.NewQNameValue(xmlda.QName{Space: "http://www.w3.org/2000/xmlns/", Local: "a"}),
		"uint64":      xmlda.NewUint64(math.MaxUint64), "int64": xmlda.NewInt64(math.MinInt64),
		"empty anyType array": xmlda.NewArrayValue(xmlda.NewAnyArray(nil)),
		"array of nils": xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "anyType"}),
			xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "gYear"}), xmlda.NewNil(xmlda.QName{Space: xmlda.Namespace, Local: "OPCQuality"}),
			xmlda.NewNil(xmlda.QName{Space: xmlda.Namespace, Local: "ArrayOfInt"})})),
		"strings with nil": xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{nil, new(string)})),
	}
	for _, d := range literals["duration"] {
		build["duration "+d] = duration(d)
	}
	for name, at := range times {
		build["dateTime "+name], build["time "+name], build["date "+name] = xmlda.NewDateTime(at), xmlda.NewTime(at), xmlda.NewDate(at)
		build["ArrayOfDateTime "+name] = xmlda.NewArrayValue(xmlda.NewDateTimeArray([]time.Time{at}))
	}
	for _, q := range []xmlda.QualityField{xmlda.QualityBad, xmlda.QualityBadConfigurationError, xmlda.QualityBadNotConnected, xmlda.QualityBadDeviceFailure,
		xmlda.QualityBadSensorFailure, xmlda.QualityBadLastKnownValue, xmlda.QualityBadCommFailure, xmlda.QualityBadOutOfService,
		xmlda.QualityBadWaitingForInitialData, xmlda.QualityUncertain, xmlda.QualityUncertainLastUsableValue, xmlda.QualityUncertainSensorNotAccurate,
		xmlda.QualityUncertainEUExceeded, xmlda.QualityUncertainSubNormal, xmlda.QualityGood, xmlda.QualityGoodLocalOverride, "nosuch", ""} {
		for _, l := range []xmlda.LimitField{xmlda.LimitNone, xmlda.LimitLow, xmlda.LimitHigh, xmlda.LimitConstant, "nosuch"} {
			build[fmt.Sprintf("quality %q %q", q, l)] = xmlda.NewQualityValue(xmlda.NewQuality(q, l, 255))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(build)) {
		if build[name].CheckEncodable() == nil {
			accepted["built"]++
			add(name, build[name])
		}
	}

	bad := map[string]string{}
	for i, verdict := range lint(t, docs) {
		if verdict != "" && disputed[names[i]] == "" {
			bad[names[i]] = verdict + "\n" + string(docs[i])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bad)) {
		t.Errorf("%q makes an invalid reply: %s", name, bad[name])
	}
	t.Logf("%d replies from %d accepted literals and arrays and %d values of %d that were built",
		len(docs), len(docs)/2-accepted["built"], accepted["built"], len(build))
}

// duration is a value with a literal that need not be one, which
// xmlda.NewDuration refuses.
func duration(literal string) xmlda.Value {
	var v xmlda.Value
	valuecheck.SetDuration(&v, literal)
	return v
}
