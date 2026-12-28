package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Tests that what a Write hands to the backend is what the client sent: a value
// that says something else as a whole than its text alone is refused, not cut
// down to the text.

// writeValues writes items with the given content in one request, and returns
// the result codes and the values that the backend got, nil for none.
func writeValues(t *testing.T, contents ...string) (codes []string, got []*xmlda.Value) {
	t.Helper()
	got = make([]*xmlda.Value, len(contents))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
		Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			for _, it := range items {
				var i int
				if _, err := fmt.Sscan(it.Ref.ItemName, &i); err != nil {
					t.Error(err)
				}
				got[i] = &it.Value
			}
			return make(writeResults, len(items)), nil
		})}, Config{}, nil)
	var items strings.Builder
	for i, c := range contents {
		fmt.Fprintf(&items, `<Items ItemName="%d">%s</Items>`, i, c)
	}
	body := strings.Replace(writeBody("false", "", items.String()), "<Write ", `<Write xmlns:opc="`+xmlda.Namespace+`" xmlns:v="urn:v" `, 1)
	resp := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, body))
	if len(resp.RItemList.Items) != len(contents) {
		t.Fatalf("%d results for %d items", len(resp.RItemList.Items), len(contents))
	}
	for _, it := range resp.RItemList.Items {
		codes = append(codes, it.ResultID.Local)
	}
	return codes, got
}

// typed is a <Value>; a type without a prefix is one of XML Schema.
func typed(xsiType, content string) string {
	if !strings.Contains(xsiType, ":") {
		xsiType = "xsd:" + xsiType
	}
	return `<Value xsi:type="` + xsiType + `">` + content + `</Value>`
}

// expectRefused writes the contents, a good value before and after each, and
// wants E_BADTYPE for them and the good ones written.
func expectRefused(t *testing.T, contents []string) {
	t.Helper()
	all := []string{intValue}
	for _, c := range contents {
		all = append(all, c, intValue)
	}
	codes, got := writeValues(t, all...)
	for i, c := range all {
		if i%2 == 0 {
			if codes[i] != "" || got[i] == nil {
				t.Errorf("the good value after %s was not written: %q", all[max(i-1, 0)], codes[i])
			}
		} else if codes[i] != "E_BADTYPE" || got[i] != nil {
			t.Errorf("%s: result %q, the backend got %v; want E_BADTYPE and nothing", c, codes[i], got[i])
		}
	}
}

func TestWrite_NothingIsLeftOutOfAValue(t *testing.T) {
	scalars := map[string]string{"string": "a", "boolean": "1", "float": "1", "double": "1", "decimal": "1", "long": "1", "int": "1", "short": "1",
		"byte": "1", "unsignedLong": "1", "unsignedInt": "1", "unsignedShort": "1", "unsignedByte": "1", "base64Binary": "AQ==",
		"dateTime": "2026-01-01T00:00:00Z", "time": "00:00:00Z", "date": "2026-01-01Z", "duration": "P1D", "QName": "xsd:a",
		"gYear": "2026", "hexBinary": "aa", "token": "a", "integer": "1"}
	arrays := map[string]string{"byte": "1", "short": "1", "unsignedShort": "1", "int": "1", "unsignedInt": "1", "long": "1", "unsignedLong": "1",
		"float": "1", "decimal": "1", "double": "1", "boolean": "1", "string": "a", "dateTime": "2026-01-01T00:00:00Z"}
	arrayOf := func(elem string) string { return "opc:ArrayOf" + strings.ToUpper(elem[:1]) + elem[1:] }

	t.Run("child element", func(t *testing.T) {
		all := []string{typed("int", "1<a>5</a>2"), typed("string", "<b/>"), typed("int", "<a>1</a>"), typed("dateTime", "<Value>2026-01-01T00:00:00Z</Value>")}
		for typ, literal := range scalars {
			all = append(all, typed(typ, literal+"<a/>"), typed("opc:ArrayOfAnyType", `<anyType xsi:type="xsd:`+typ+`">`+literal+`<a>x</a></anyType>`))
		}
		for elem, literal := range arrays {
			all = append(all, typed(arrayOf(elem), "<"+elem+">"+literal+"<a/></"+elem+">"))
		}
		all = append(all, typed("opc:OPCQuality", "<a/>"))
		expectRefused(t, all)
	})
	t.Run("text in an array", func(t *testing.T) {
		all := []string{typed("opc:ArrayOfInt", "junk"), typed("opc:ArrayOfInt", "<![CDATA[junk]]>"), typed("opc:ArrayOfInt", "\u00a0")}
		for elem, literal := range arrays {
			el := "<" + elem + ">" + literal + "</" + elem + ">"
			all = append(all, typed(arrayOf(elem), "1"+el), typed(arrayOf(elem), el+"\n 2 "+el), typed(arrayOf(elem), el+","))
		}
		all = append(all, typed("opc:ArrayOfAnyType", "junk"), typed("opc:ArrayOfAnyType", "junk"+`<anyType xsi:type="xsd:int">1</anyType>`))
		expectRefused(t, all)
	})
	t.Run("nil with content", func(t *testing.T) {
		null := func(xsiType, content string) string {
			return strings.Replace(typed(xsiType, content), "<Value", `<Value xsi:nil="true"`, 1)
		}
		expectRefused(t, []string{null("int", "5"), null("hexBinary", "zz"), null("string", "x"), null("v:Struct", "<x/>"), null("opc:ArrayOfInt", "<int>1</int>"),
			null("opc:OPCQuality", "x"), `<Value xsi:nil="1">5</Value>`,
			typed("opc:ArrayOfString", `<string xsi:nil="true">a</string>`), typed("opc:ArrayOfString", `<string xsi:nil="true"><a/></string>`),
			typed("opc:ArrayOfAnyType", `<anyType xsi:nil="true">a</anyType>`), typed("opc:ArrayOfAnyType", `<anyType xsi:nil="true" xsi:type="xsd:int">1</anyType>`),
		})
	})
	t.Run("nil element", func(t *testing.T) {
		var all []string
		for elem, literal := range arrays {
			if elem != "string" {
				all = append(all, typed(arrayOf(elem), "<"+elem+` xsi:nil="true"/>`), typed(arrayOf(elem), "<"+elem+` xsi:nil="true">`+literal+"</"+elem+">"))
			}
		}
		expectRefused(t, all)
	})
	t.Run("type of an element", func(t *testing.T) {
		all := []string{typed("opc:ArrayOfInt", `<int xsi:type="opc:int">5</int>`), typed("opc:ArrayOfInt", `<int xsi:type="int">5</int>`),
			typed("opc:ArrayOfInt", `<int xsi:type="nosuch:int">5</int>`), typed("opc:ArrayOfInt", `<int xsi:type="">5</int>`),
			typed("opc:ArrayOfString", `<string xsi:nil="true" xsi:type="xsd:int"/>`)}
		for elem, literal := range arrays {
			other := "string"
			if elem == other {
				other = "anyURI"
			}
			all = append(all, typed(arrayOf(elem), "<"+elem+` xsi:type="xsd:`+other+`">`+literal+"</"+elem+">"))
		}
		expectRefused(t, all)
	})
	t.Run("base64", func(t *testing.T) {
		expectRefused(t, []string{typed("base64Binary", "AR=="), typed("base64Binary", "AQJ="), typed("base64Binary", "AQIDAR=="), typed("base64Binary", "\u00a0AQ==")})
	})
	t.Run("quality", func(t *testing.T) {
		codes, got := writeValues(t, intValue+`<Quality QualityField="good">bad</Quality>`, intValue+`<Quality QualityField="good"> </Quality>`)
		if codes[0] != "E_BADTYPE" || got[0] != nil || codes[1] != "" || got[1] == nil {
			t.Errorf("results %q, the backend got %v", codes, got)
		}
	})
}

// TestWrite_ADeclarationInAValueRefusesTheRequest: not only the item, since the
// document is not well-formed (TestMarkupDeclaration_IsRefused).
func TestWrite_ADeclarationInAValueRefusesTheRequest(t *testing.T) {
	for _, c := range []string{typed("int", "1<!x>2"), typed("opc:ArrayOfInt", "<!x><int>1</int>"), typed("string", "a<!DOCTYPE b>")} {
		calls := &atomic.Int64{}
		be := calledBackend{calls}
		h := newTestHandler(t, backend.Backend{Status: be, Reader: be, Writer: be}, Config{}, nil)
		items := `<Items ItemName="0">` + intValue + `</Items><Items ItemName="1">` + c + `</Items>`
		body := strings.Replace(writeBody("false", "", items), "<Write ", `<Write xmlns:opc="`+xmlda.Namespace+`" `, 1)
		resp := postSOAP(t, h, body)
		if raw := readBody(t, resp); resp.StatusCode != http.StatusInternalServerError || calls.Load() != 0 {
			t.Errorf("%s: status %d and %d backend calls, want 500 and none\n%s", c, resp.StatusCode, calls.Load(), raw)
		}
	}
}

// TestWrite_WhatDoesNotChangeAValue: these say nothing about the value, by the
// rules of XML or because the element they belong to is not the value's.
func TestWrite_WhatDoesNotChangeAValue(t *testing.T) {
	ints := func(i ...int32) xmlda.Value { return xmlda.NewArrayValue(xmlda.NewInt32Array(i)) }
	str := xmlda.NewString
	for _, tc := range []struct {
		name, content string
		want          xmlda.Value
	}{
		{"comment", typed("int", "1<!-- 5 -->2"), xmlda.NewInt32(12)},
		{"processing instruction", typed("int", "1<?a 5?>2"), xmlda.NewInt32(12)},
		{"CDATA", typed("int", "<![CDATA[1]]>2"), xmlda.NewInt32(12)},
		{"CDATA with markup", typed("string", "<![CDATA[<a>5</a>]]>"), str("<a>5</a>")},
		{"comment in an array", typed("opc:ArrayOfInt", "<!-- x --><int>1<!-- x --></int><?x y?>\r\n\t <int>2</int>"), ints(1, 2)},
		{"unknown attribute", strings.Replace(typed("int", "1"), "<Value", `<Value a="b" v:c="d"`, 1), xmlda.NewInt32(1)},
		{"unknown attribute of an element", typed("opc:ArrayOfInt", `<int a="b">1</int>`), ints(1)},
		{"the element's own type", typed("opc:ArrayOfInt", `<int xsi:type="xsd:int">1</int>`), ints(1)},
		{"not nil", typed("opc:ArrayOfInt", `<int xsi:nil="false">1</int>`), ints(1)},
		{"whitespace collapses", typed("int", " \t\r\n1 "), xmlda.NewInt32(1)},
		{"whitespace of a string", typed("string", " \ta\n "), str(" \ta\n ")},
		{"line end", typed("string", "a\r\nb"), str("a\nb")},
		{"whitespace in base64", typed("base64Binary", " A\nQ = \t="), xmlda.NewBytes([]byte{1})},
		{"empty array", typed("opc:ArrayOfInt", " \n<!-- none -->"), ints()},
		{"nil with whitespace", `<Value xsi:nil="true" xsi:type="xsd:int"> <!-- --></Value>`, xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "int"})},
		{"nil string", typed("opc:ArrayOfString", `<string xsi:nil="true"/><string/>`), xmlda.NewArrayValue(xmlda.NewNullableStringArray([]*string{nil, new(string)}))},
		{"text beside Value", "text" + typed("int", "1") + `<foo xmlns="">5</foo>`, xmlda.NewInt32(1)},
		{"name of an anyType element", typed("opc:ArrayOfAnyType", `<foo xsi:type="xsd:int">1</foo>`), xmlda.NewArrayValue(xmlda.NewAnyArray([]xmlda.Value{xmlda.NewInt32(1)}))},
		{"tenth digit of a second", typed("dateTime", "2026-01-01T00:00:00.1234567899Z"), xmlda.NewDateTime(time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC))},
	} {
		codes, got := writeValues(t, tc.content)
		if codes[0] != "" || got[0] == nil || !got[0].Equal(tc.want) {
			t.Errorf("%s: %s gave %q, the backend got %v; want %v", tc.name, tc.content, codes[0], got[0], tc.want)
		}
	}
}

// TestWrite_OnlyLiteralsOfTheType: Go's parsers accept more than XML Schema
// does, and so would write 0.25 or 10 where the client sent something that is
// no number. testdata/literals.json has all of them.
func TestWrite_OnlyLiteralsOfTheType(t *testing.T) {
	expectRefused(t, []string{
		typed("double", "0x1p-2"), typed("double", "1_0"), typed("float", "+nan"), typed("double", "-NaN"), typed("double", "in f"),
		typed("float", "inf\u00a0"), typed("boolean", "T"), typed("boolean", "f"), typed("boolean", "yes"), typed("boolean", "true\u00a0"),
		typed("dateTime", "2026-01-01"), typed("dateTime", "2026-01-01T00:00:00,5Z"), typed("dateTime", "2026-01-01T00:00:00+14:01"),
		typed("time", "1:00:00"), typed("date", "2026-01-01+23:59"), typed("int", "\u00a01"), typed("QName", "\u00a0xsd:a"),
		typed("opc:ArrayOfDouble", "<double>1</double><double>0x10</double>"),
	})
}

// TestWrite_FormsOfClientLibraries: what they write in place of a literal
// (toleratedLiterals in package wire) reaches the backend as the value it
// means, and is read back as that value's literal.
func TestWrite_FormsOfClientLibraries(t *testing.T) {
	inf, nan := math.Inf(1), math.NaN()
	reader := newTestReader()
	ref := backend.ItemRef{ItemName: "A"}
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: reader, Writer: &testWriter{reader: reader}}, Config{}, nil)
	for _, tc := range []struct {
		content string
		want    xmlda.Value
		literal string
	}{
		{typed("boolean", "True"), xmlda.NewBool(true), "true"},
		{typed("boolean", "FALSE"), xmlda.NewBool(false), "false"},
		{typed("double", "nan"), xmlda.NewFloat64(nan), "NaN"},
		{typed("double", "inf"), xmlda.NewFloat64(inf), "INF"},
		{typed("double", "-Infinity"), xmlda.NewFloat64(-inf), "-INF"},
		{typed("float", "NAN"), xmlda.NewFloat32(float32(nan)), "NaN"},
		{typed("float", "+Infinity"), xmlda.NewFloat32(float32(inf)), "INF"},
		{typed("float", "-inf"), xmlda.NewFloat32(float32(-inf)), "-INF"},
		{`<Value xsi:type="ArrayOfBoolean"><boolean>True</boolean></Value>`, xmlda.NewArrayValue(xmlda.NewBoolArray([]bool{true})), "true"},
		{`<Value xsi:type="ArrayOfDouble"><double>-inf</double></Value>`, xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{-inf})), "-INF"},
	} {
		reader.Set(ref, xmlda.NewInt32(5))
		reply := decodeResponse[wire.WriteResponse](t, postSOAP(t, h, writeBody("false", "", `<Items ItemName="A">`+tc.content+`</Items>`)))
		got := reader.values[ref]
		if code := reply.RItemList.Items[0].ResultID; !code.IsZero() || fmt.Sprint(got) != fmt.Sprint(tc.want) || got.TypeName() != tc.want.TypeName() {
			t.Errorf("%s: %v, the backend has %v, want %v", tc.content, code, got, tc.want) // NaN is not equal to itself
		}
		if raw := readBody(t, postSOAP(t, h, readRequestBody([]string{"A"}))); !strings.Contains(raw, ">"+tc.literal+"</") {
			t.Errorf("%s is read back as %s, want %s", tc.content, raw, tc.literal)
		}
	}
}

// TestQNameValue_NamespaceIsAURI: a QName is "an anyURI and an NCName" (XML
// Schema Part 2 §3.2.18). A client could not read a reply with another one.
func TestQNameValue_NamespaceIsAURI(t *testing.T) {
	qname := func(uri string) string {
		return `<Value xmlns:q="` + uri + `" xsi:type="xsd:QName">q:a</Value>`
	}
	expectRefused(t, []string{qname("%zz"), qname("a#b#c"), qname("http://a.example/[b]"),
		`<Value xmlns:q="%zz" xsi:type="opc:ArrayOfAnyType"><anyType xsi:type="xsd:QName">q:a</anyType></Value>`})
	if codes, got := writeValues(t, qname("urn:v"), qname("a b"), qname("http://a.example/%20")); strings.Join(codes, "") != "" || got[1] == nil {
		t.Errorf("results %q, the backend got %v", codes, got)
	}

	bad := xmlda.NewQNameValue(xmlda.QName{Space: "%zz", Local: "a"})
	h := costHandler(t, bad, Config{})
	resp := decodeResponse[wire.ReadResponse](t, postSOAP(t, h, readRequestBody([]string{"A"})))
	if it := resp.RItemList.Items[0]; it.ResultID != xmlda.ErrFail || it.Value != nil {
		t.Errorf("a backend's value: %+v, want E_FAIL and no value", it)
	}

	for uri, ok := range map[string]bool{"%zz": false, "urn:a}b": false, "urn:\uFFFD": false, "urn:bad\x01": false, "http://www.w3.org/2000/xmlns/": false,
		"urn:v": true, "a b": true, "urn:größe": true, "../rel": true, "{x": true} {
		if p := (backend.Property{Namespace: uri, Name: "p"}); h.hasPropertyName(p) != ok {
			t.Errorf("the property %s: sent %v, want %v", p.QName(), !ok, ok)
		}
	}
}

// TestWrite_LongLiteralIsNotSentBack: the error text says what is wrong with a
// literal and how it begins. All of it, with its characters escaped, would be
// three times the request.
func TestWrite_LongLiteralIsNotSentBack(t *testing.T) {
	const size = 100_000
	for _, content := range []string{
		typed("int", strings.Repeat("\u00a0", size)), typed("int", strings.Repeat("9", size)), typed("double", "1"+strings.Repeat("0", size)),
		typed("dateTime", strings.Repeat("x", size)), typed("QName", strings.Repeat("\u00a0", size)),
		typed("QName", strings.Repeat("x", size)+":a"), typed("QName", "a"+strings.Repeat("x", size)),
		typed("opc:ArrayOfInt", "<int>"+strings.Repeat("x", size)+"</int>"),
	} {
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Writer: &testWriter{reader: newTestReader()}}, Config{}, nil)
		raw := readBody(t, postSOAP(t, h, writeBody("true", `<Options ReturnDiagnosticInfo="true"/>`, `<Items ItemName="A">`+strings.ReplaceAll(content, "opc:", "")+`</Items>`)))
		if !strings.Contains(raw, "could not read Value") || len(raw) > 5000 {
			t.Errorf("%.40s: a reply of %d bytes: %.900s", content, len(raw), raw)
		}
	}
}

// TestWrite_ReferenceToNoCharacter: a reference to what is no character of XML
// (XML 1.0 §4.1, "Legal Character") makes the document one that is not
// well-formed, so the reply is a fault and nothing is written, not the good
// value next to it either. encoding/xml reads one to a surrogate as U+FFFD.
func TestWrite_ReferenceToNoCharacter(t *testing.T) {
	write := func(items string) (raw string, written []string) {
		h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(),
			Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
				for _, it := range items {
					written = append(written, it.Ref.ItemName)
				}
				return make(writeResults, len(items)), nil
			})}, Config{}, nil)
		return readBody(t, postSOAP(t, h, strings.Replace(writeBody("false", "", items), "<Write ", `<Write xmlns:opc="`+xmlda.Namespace+`" `, 1))), written
	}
	item := func(value string) string { return `<Items ItemName="A">` + value + `</Items>` }
	good := `<Items ItemName="B">` + intValue + `</Items>`
	for _, ref := range []string{"&#xD800;", "&#xdfff;", "&#55296;", "&#x0000D800;", "&#xD83D;&#xDE00;", "&#0;", "&#xFFFE;", "&#x1F;", "&#x110000;"} {
		for name, items := range map[string]string{
			"string":           item(typed("string", "a"+ref+"b")),
			"after CDATA":      item(typed("string", "<![CDATA[a]]>"+ref)),
			"token":            item(typed("token", ref)),
			"array":            item(typed("opc:ArrayOfString", "<string>"+ref+"</string>")),
			"any":              item(typed("opc:ArrayOfAnyType", `<anyType xsi:type="xsd:string">`+ref+"</anyType>")),
			"vendor's type":    item(typed("opc:Struct", `<a b="`+ref+`"/>`)),
			"name of the item": `<Items ItemName="A` + ref + `">` + intValue + `</Items>`,
		} {
			raw, written := write(items + good)
			if !strings.Contains(raw, "Fault>") || !strings.Contains(raw, "malformed request") || len(written) != 0 {
				t.Errorf("%s with %s: wrote %q, the reply is %.400s", name, ref, written, raw)
			}
		}
	}
	// None of these is such a reference.
	for content, want := range map[string]string{
		"&#xFFFD;":                   "\uFFFD",
		"\uFFFD":                     "\uFFFD",
		"\uFFFD&#xD7FF;":             "\uFFFD\uD7FF",
		"&#x1F600;&#xE000;":          "\U0001F600\uE000",
		"<![CDATA[&#xD800;\uFFFD]]>": "&#xD800;\uFFFD",
		"\uFFFD&amp;#xD800;":         "\uFFFD&#xD800;",
		"\uFFFD<!--&#xD800;-->":      "\uFFFD",
	} {
		codes, got := writeValues(t, typed("string", content))
		if codes[0] != "" || got[0] == nil {
			t.Errorf("%q: refused with %q", content, codes[0])
		} else if s, err := got[0].StringValue(); err != nil || s != want {
			t.Errorf("%q: the backend got %q (%v), want %q", content, s, err, want)
		}
	}
}
