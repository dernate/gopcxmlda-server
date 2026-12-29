package wire

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// fuzzLimits are limits like the server's, small enough to keep an execution
// short.
var fuzzLimits = DocumentLimits{
	MaxElementDepth: DefaultMaxElementDepth, MaxNamespaceLength: DefaultMaxNamespaceLength,
	MaxItems: 1000, MaxSize: 1 << 20,
}

// addDocuments adds the request and response documents of the tests' testdata.
func addDocuments(f *testing.F, add func([]byte)) {
	f.Helper()
	n := 0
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
			add(raw)
			n++
		}
	}
	if n == 0 {
		f.Fatal("no testdata documents")
	}
}

// requestSeeds are requests with what the testdata documents do not have.
func requestSeeds() []string {
	op := func(name, attrs, content string) string {
		return `<e:Envelope xmlns:e="http://schemas.xmlsoap.org/soap/envelope/"><e:Body><` + name +
			` xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + XSINamespace + `" ` +
			attrs + `>` + content + `</` + name + `></e:Body></e:Envelope>`
	}
	value := func(attrs, content string) string {
		return op("Write", `ReturnValuesOnReply="true"`, `<Options LocaleID="de-DE" RequestDeadline="2026-01-02T03:04:05.5+01:00"/>`+
			`<ItemList ItemPath="p"><Items ItemName="i" ClientItemHandle="h" Timestamp="2026-01-02T03:04:05Z">`+
			`<Value `+attrs+`>`+content+`</Value><Quality QualityField="uncertain" LimitField="low" VendorField="7"/></Items></ItemList>`)
	}
	return []string{
		value(`xsi:type="xsd:int"`, "5"),
		value(`xsi:type="ArrayOfString"`, `<string>a</string><string xsi:nil="true"/><string/>`),
		value(`xsi:type="ArrayOfAnyType"`, `<anyType xsi:type="xsd:decimal">1.5</anyType><anyType xsi:nil="true"/>`),
		value(`xsi:type="ArrayOfDateTime"`, `<dateTime>2026-01-02T03:04:05+14:00</dateTime>`),
		value(`xsi:type="OPCQuality"`, `<x/>`),
		value(`xmlns:v="urn:v" xsi:type="v:T"`, `<v:a xml:lang="de" k="1">x</v:a>`),
		value(`xsi:type="xsd:QName" xmlns:q="urn:q"`, "q:name"),
		op("Read", "", `<Options ReturnDiagnosticInfo="true"/><ItemList MaxAge="100" ReqType="xsd:int"><Items ItemName="a"/><Items ItemName="b" ReqType="xsd:no"/></ItemList>`),
		op("Subscribe", `ReturnValuesOnReply="true" SubscriptionPingRate="1000"`, `<ItemList RequestedSamplingRate="100" EnableBuffering="true" Deadband="1.5"><Items ItemName="a" Deadband="0"/></ItemList>`),
		op("SubscriptionPolledRefresh", `HoldTime="2026-01-02T03:04:05" WaitTime="5" ReturnAllItems="true"`, `<ServerSubHandles>a</ServerSubHandles><ServerSubHandles>b</ServerSubHandles>`),
		op("SubscriptionCancel", `ServerSubHandle="h" ClientRequestHandle="c"`, ""),
		op("Browse", `ItemName="a" BrowseFilter="branch" MaxElementsReturned="3" ReturnAllProperties="true" xmlns:v="urn:v"`, `<PropertyNames>v:p</PropertyNames>`),
		op("GetProperties", `ReturnPropertyValues="true" ReturnErrorText="false" xmlns:o="`+xmlda.Namespace+`"`, `<ItemIDs ItemName="a" ItemPath="p"/><PropertyNames>o:value</PropertyNames>`),
		op("GetStatus", `LocaleID="en"`, ""),
	}
}

// decodeErrors reports whether any part of v was recorded as undecodable.
func decodeErrors(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return !v.IsNil() && decodeErrors(v.Elem())
	case reflect.Slice:
		for i := range v.Len() {
			if decodeErrors(v.Index(i)) {
				return true
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			if field.Name == "DecodeErr" && !v.Field(i).IsNil() {
				return true
			}
			if decodeErrors(v.Field(i)) {
				return true
			}
		}
	}
	return false
}

// checkRequest decodes doc as a request of type T. What is accepted without
// reservation has to encode to well-formed XML, which decodes again and then
// encodes to the same.
func checkRequest[T any](t *testing.T, doc *Document) {
	var env soap.Envelope[T]
	if doc.Decode(&env) != nil || env.Body.Content == nil || decodeErrors(reflect.ValueOf(env.Body.Content)) {
		return
	}
	encode := func(content *T) []byte {
		out, err := xml.Marshal(soap.Envelope[T]{Body: soap.Body[T]{Content: content}})
		if err != nil {
			t.Fatalf("an accepted request cannot be encoded: %v\n%+v", err, *content)
		}
		return out
	}
	first := encode(env.Body.Content)
	if err := checkNamespaceWellFormed(first); err != nil {
		t.Fatalf("encoded request: %v:\n%s", err, first)
	}
	again, err := NewDocument(first)
	if err != nil {
		t.Fatalf("encoded request is refused: %v\n%s", err, first)
	}
	var back soap.Envelope[T]
	if err := again.Decode(&back); err != nil || back.Body.Content == nil {
		t.Fatalf("encoded request does not decode: %v\n%s", err, first)
	}
	if decodeErrors(reflect.ValueOf(back.Body.Content)) {
		t.Fatalf("encoded request decodes with item errors: %s\n%+v", first, *back.Body.Content)
	}
	if second := encode(back.Body.Content); !bytes.Equal(first, second) {
		t.Fatalf("not stable:\n%s\n%s", first, second)
	}
}

// FuzzRequest feeds arbitrary bytes, as they come from the network, to the
// way the server takes a request apart: character set, namespace table,
// envelope, operation and the request decoder of that operation.
func FuzzRequest(f *testing.F) {
	addDocuments(f, func(raw []byte) { f.Add(raw, "") })
	for _, s := range requestSeeds() {
		f.Add([]byte(s), "")
		f.Add([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?>`+s), "utf-8")
		f.Add([]byte(s), "windows-1252")
	}
	f.Fuzz(func(t *testing.T, raw []byte, charset string) {
		var charsets []string
		if charset != "" {
			charsets = []string{charset}
		}
		doc, err := NewDocumentWithCharset(raw, charsets, fuzzLimits)
		if err != nil {
			var de *DocumentError
			if !errors.As(err, &de) {
				t.Fatalf("%T %v, want a *DocumentError", err, err)
			}
			return
		}
		doc.DoubtfulCharset()
		op, ok, err := doc.IdentifyOperation()
		if err != nil {
			t.Fatalf("IdentifyOperation of an accepted document: %v", err)
		}
		if !ok {
			var env soap.Envelope[struct{}]
			_ = doc.Decode(&env)
			return
		}
		switch op.Name.Local {
		case "Read":
			checkRequest[ReadRequest](t, doc)
		case "Write":
			checkRequest[WriteRequest](t, doc)
		case "Subscribe":
			checkRequest[SubscribeRequest](t, doc)
		case "SubscriptionPolledRefresh":
			checkRequest[SubscriptionPolledRefreshRequest](t, doc)
		case "SubscriptionCancel":
			checkRequest[SubscriptionCancelRequest](t, doc)
		case "Browse":
			checkRequest[BrowseRequest](t, doc)
		case "GetProperties":
			checkRequest[GetPropertiesRequest](t, doc)
		case "GetStatus":
			checkRequest[GetStatusRequest](t, doc)
		default:
			t.Fatalf("operation %v has no case here", op.Name)
		}
	})
}

// FuzzCharset: what the character set handling accepts is UTF-8 without an
// XML declaration, means the same when read again, and means the same when it
// is sent in UTF-16.
func FuzzCharset(f *testing.F) {
	addDocuments(f, func(raw []byte) { f.Add(raw, "", []byte(nil)) })
	const xml = "text/xml; charset="
	for _, enc := range []string{"UTF-8", "utf-16", "UTF-16LE", "ISO-8859-1", "windows-1252", "US-ASCII", "latin1", "ebcdic"} {
		f.Add([]byte(`<?xml version="1.0" encoding="`+enc+`"?><a b="`+"\xe4\x80\x9f"+`">ü</a>`), "", []byte(nil))
		f.Add([]byte("<a>\xe4\x80</a>"), xml+enc, []byte(nil))
		f.Add([]byte("<a>\x81\x8d</a>"), xml+enc, []byte(nil))
		f.Add([]byte("\xef\xbb\xbf<a>b</a>"), xml+enc, []byte(nil))
		f.Add([]byte("<a>b</a>"), "application/soap+xml; action=urn:a; charset="+enc+"; charset=utf-8", []byte(nil))
	}
	// The declaration in the forms XML allows, and in some it does not.
	for _, decl := range []string{
		`<?xml version = "1.0" encoding = "ISO-8859-1" ?>`, "<?xml\tversion\n=\r'1.0'\tencoding\t=\t'iso-8859-1'?>",
		`<?xml version="1.0" encoding ="US-ASCII" standalone= 'yes'?>`, `<?xml version="1.0" encoding= "Windows-1252"?>`,
		`<?xml version="1.0" encoding=ISO-8859-1?>`, `<?xml version="1.0" standalone="yes" encoding="ISO-8859-1"?>`,
		`<?xml encoding="ISO-8859-1"?>`, `<?xml version="1.0" encoding="UTF-8" encoding="ISO-8859-1"?>`,
		` <?xml version="1.0" encoding="ISO-8859-1"?>`, `<?xml-stylesheet encoding="ISO-8859-1"?>`,
	} {
		f.Add([]byte(decl+"<a>\xc3\xbc</a>"), "", []byte(nil))
		f.Add([]byte(decl+"<a>\xc3\xbc</a>"), xml+"windows-1252", []byte(nil))
	}
	f.Add([]byte("\xef\xbb\xbf<a/>"), "", []byte(nil))
	f.Add([]byte("\xff\xfe<\x00a\x00/\x00>\x00"), "", []byte(nil))
	f.Add([]byte("\xfe\xff\x00<\x00a\x00/\x00>"), xml+"iso-8859-1", []byte(nil))
	f.Add([]byte("<\x00a\x00>\x00\x00\xd8<\x00/\x00a\x00>\x00"), "", []byte(nil))
	// UTF-16 with surrogates that are not paired, an odd byte, a pair and
	// U+FFFD; US-ASCII with a byte that it does not have.
	for _, units := range [][]uint16{{0xd800}, {0xdc00}, {0xd800, 'x'}, {0xdc00, 0xd800}, {0xd83d, 0xde00, 0xfffd}} {
		doc := slices.Concat(utf16Units("\ufeff<a>"), units, utf16Units("</a>"))
		var le, be []byte
		for _, u := range doc {
			le, be = binary.LittleEndian.AppendUint16(le, u), binary.BigEndian.AppendUint16(be, u)
		}
		for _, b := range [][]byte{le, be, le[2:], be[2:], append(slices.Clone(le), 'x')} {
			f.Add(b, "", []byte(nil))
		}
	}
	f.Add([]byte(`<?xml version="1.0" encoding="US-ASCII"?><a>`+"\x80</a>"), "", []byte(nil))
	// A quoted value that ends in a backslash.
	f.Add([]byte("<a/>"), `text/xml; a=b:c; x="\`, []byte(nil))
	f.Add([]byte("<a/>"), `text/xml; charset="l1\`, []byte(nil))
	// Several charsets that are not the same text; a byte-order mark and
	// UTF-16 with a declaration that says something else; a name of one byte
	// order; the extended forms of a charset.
	f.Add([]byte("<a>\xc3\xbc</a>"), xml+"utf-8; charset=iso-8859-1", []byte(nil))
	f.Add([]byte("<a>\xc3\xbc</a>"), xml+"iso-8859-1; charset=utf-8", []byte(nil))
	f.Add([]byte("\xef\xbb\xbf"+`<?xml version="1.0" encoding="ISO-8859-1"?><a>`+"\xc3\xbc</a>"), "", []byte(nil))
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		for _, doc := range []string{`<?xml version="1.0" encoding="UTF-8"?><a/>`, `<?xml version="1.0" encoding="UTF-16BE"?><a/>`} {
			var wide []byte
			for _, u := range utf16Units("\ufeff" + doc) {
				wide = order.AppendUint16(wide, u)
			}
			f.Add(wide, "", []byte(nil))
			f.Add(wide, xml+"UTF-16BE", []byte(nil))
		}
	}
	for _, p := range []string{
		"charset*=utf-8''utf-8", "charset=iso-8859-1; charset*=utf-8''utf-8", "charset=iso-8859-1; charset*0=utf-8",
		"a=b:c; charset*=utf-8''utf-8", `action="urn:charset*"`,
	} {
		f.Add([]byte("<a>\xc3\xbc</a>"), "text/xml; "+p, []byte(nil))
	}
	// Headers built from headerParameters: each parameter alone and each pair,
	// before texts that the encodings read differently and one that none does.
	for i := range headerParameters {
		for _, value := range []string{"v", "\xc3\xbc", "\xfc", "\x80"} {
			f.Add([]byte("<a>"+value+"</a>"), "", []byte{0, byte(i)})
		}
		for j := range headerParameters {
			f.Add([]byte("<a>\xc3\xbc</a>"), "", []byte{1, byte(i), byte(j)})
		}
	}
	// A header of bytes that are mutated at random is rarely one that can be
	// read, or that the oracle below can judge. So shape, if it is not empty,
	// stands for the header: it chooses parameters whose meaning is known.
	//
	// One mistake this target cannot see: a check of the UTF-8 bytes that is
	// left out of the decision about the encoding. errNotUTF8 refuses such a
	// document all the same (NewDocumentWithCharset); TestEncodingRule tells
	// the two apart by the text.
	f.Fuzz(func(t *testing.T, raw []byte, contentType string, shape []byte) {
		var named []string
		var extended, certain bool
		if len(shape) > 0 {
			contentType, named, extended = buildContentType(shape)
			certain = true
		} else {
			named, extended, certain = readPlainContentType(contentType)
		}
		charsets, err := CharsetsOfContentType([]string{contentType})
		switch {
		case !certain:
			named = charsets
		case extended && err == nil:
			t.Fatalf("accepted with an extended form of charset: %q", contentType)
		case !extended && err != nil && len(contentType) <= MaxContentTypeLen:
			t.Fatalf("%q has nothing that cannot be read, but: %v", contentType, err)
		}
		if err != nil {
			return
		}
		doc, use, err := normalizeDocument(raw, charsets, fuzzLimits.MaxSize)
		if err != nil || use.refusal != nil {
			return
		}
		if int64(len(doc)) > fuzzLimits.MaxSize {
			t.Fatalf("%d bytes, more than MaxSize", len(doc))
		}
		d, err := NewDocumentWithCharset(raw, charsets, fuzzLimits)
		if err != nil {
			return
		}
		if !utf8.Valid(d.raw) {
			t.Fatalf("accepted, but not UTF-8: %q", d.raw)
		}
		checkExact(t, raw, named, d.raw)
		if length, label, err := readXMLDeclaration(d.raw); err == nil && (length > 0 || label != "") {
			t.Fatalf("an XML declaration is left: %q", d.raw)
		}
		again, err := NewDocumentWithLimits(d.raw, fuzzLimits)
		if err != nil {
			// The only thing that may be read differently without the
			// declaration is a document that starts with something that is
			// taken for a byte-order mark or for UTF-16.
			if bytes.HasPrefix(d.raw, utf8BOM) || looksLikeUTF16(d.raw) {
				return
			}
			t.Fatalf("refused when read again: %v\n%q", err, d.raw)
		}
		same := func(what string, other *Document) {
			if other.operation != d.operation || other.envelopeNS != d.envelopeNS {
				t.Fatalf("%s: operation %v in %q, was %v in %q: %q", what,
					other.operation, other.envelopeNS, d.operation, d.envelopeNS, d.raw)
			}
		}
		same("read again", again)
		if bytes.HasPrefix(d.raw, utf8BOM) || bytes.ContainsRune(d.raw, 0) {
			return
		}
		wide := []byte{0xff, 0xfe}
		for _, u := range utf16Units(string(d.raw)) {
			wide = append(wide, byte(u), byte(u>>8))
		}
		w, err := NewDocumentWithLimits(wide, DocumentLimits{MaxElementDepth: DefaultMaxElementDepth})
		if err != nil {
			t.Fatalf("refused in UTF-16: %v\n%q", err, d.raw)
		}
		same("in UTF-16", w)
		if !bytes.Equal(w.raw, d.raw) {
			t.Fatalf("in UTF-16 the document is %q, was %q", w.raw, d.raw)
		}
	})
}

// headerParameters are parameters of a Content-Type, each with the charset it
// names; extended is one in a form of RFC 2231.
var headerParameters = []struct {
	text     string
	charsets []string
	extended bool
}{
	{text: "charset=utf-8", charsets: []string{"utf-8"}},
	{text: `charset="iso-8859-1"`, charsets: []string{"iso-8859-1"}},
	{text: "CHARSET=latin1", charsets: []string{"latin1"}},
	{text: "charset=cp1252", charsets: []string{"cp1252"}},
	{text: "charset=us-ascii", charsets: []string{"us-ascii"}},
	{text: "charset=utf-16le", charsets: []string{"utf-16le"}},
	{text: "charset=koi8-r", charsets: []string{"koi8-r"}},
	{text: `charset=""`, charsets: []string{""}},
	{text: ""},
	{text: "action=urn:a"},
	{text: `action="a;charset=koi8-r"`},
	{text: `action="a\";charset=koi8-r"`},
	{text: `action="urn:charset*"`},
	{text: `action="a;charset*=x"`},
	{text: "charset*=utf-8''utf-8", extended: true},
	{text: "charset*0=utf-8", extended: true},
}

// buildContentType makes a header of up to six of headerParameters, chosen by
// shape, and says what it names. The first byte chooses the media type.
func buildContentType(shape []byte) (header string, charsets []string, extended bool) {
	header = []string{"text/xml", "application/soap+xml"}[shape[0]%2]
	for _, c := range shape[1:min(len(shape), 7)] {
		p := headerParameters[int(c&0x7f)%len(headerParameters)]
		separator := ";"
		if c >= 0x80 {
			separator = " ; "
		}
		header += separator + p.text
		charsets = append(charsets, p.charsets...)
		extended = extended || p.extended
	}
	return header, charsets, extended
}

// plainContentType and plainParameter are the headers that can be read without
// doubt: ASCII, and no quoted string with a quote or a backslash in it.
var (
	plainContentType = regexp.MustCompile(`^[ \t]*[A-Za-z0-9+.-]+/[A-Za-z0-9+.-]+` +
		`(?:[ \t]*;(?:[ \t]*[A-Za-z0-9*._-]+=(?:"[ !#-\[\]-~]*"|[!#-\x27*-:<-\[\]-~]+))?)*[ \t]*$`)
	plainParameter = regexp.MustCompile(`;[ \t]*([A-Za-z0-9*._-]+)=(?:"([^"]*)"|([^ \t;"]+))`)
)

// readPlainContentType is the oracle for CharsetsOfContentType, written
// without it: the values of the parameters named charset, and whether one has
// an extended form of that name. certain is false for a header that is not
// plain.
func readPlainContentType(ct string) (charsets []string, extended, certain bool) {
	if !plainContentType.MatchString(ct) {
		return nil, false, false
	}
	// Matching one parameter after the other, a ";" inside a quoted value is
	// part of that value.
	for _, m := range plainParameter.FindAllStringSubmatch(ct, -1) {
		switch name := strings.ToLower(m[1]); {
		case name == "charset":
			charsets = append(charsets, m[2]+m[3])
		case strings.HasPrefix(name, "charset*"):
			extended = true
		}
	}
	return charsets, extended, true
}

func utf16Units(s string) []uint16 {
	var out []uint16
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			out = append(out, 0xd800+uint16(r>>10), 0xdc00+uint16(r&0x3ff))
			continue
		}
		out = append(out, uint16(r))
	}
	return out
}

// valueSeeds adds, for every type of testdata/literals.json, its literals.
func valueSeeds(f *testing.F) {
	f.Helper()
	raw, err := os.ReadFile("../../testdata/literals.json")
	if err != nil {
		f.Fatal(err)
	}
	var byType map[string]struct{ Valid, Invalid []string }
	if err := json.Unmarshal(raw, &byType); err != nil {
		f.Fatal(err)
	}
	for typ, l := range byType {
		for _, s := range append(l.Valid, l.Invalid...) {
			f.Add(`xsi:type="xsd:`+typ+`"`, s)
		}
	}
	for elem, s := range map[string]string{
		"string": "a", "int": "1", "unsignedShort": "65535", "float": "-INF", "double": "NaN", "decimal": "1.50",
		"boolean": "true", "long": "-9223372036854775808", "dateTime": "2026-01-02T03:04:05.123456789-14:00",
	} {
		name := "ArrayOf" + strings.ToUpper(elem[:1]) + elem[1:]
		f.Add(`xsi:type="`+name+`"`, "<"+elem+">"+s+"</"+elem+">")
	}
	f.Add(`xsi:type="ArrayOfString"`, `<string xsi:nil="true"/><string/><string> </string>`)
	f.Add(`xsi:type="ArrayOfAnyType"`, `<anyType xsi:type="ArrayOfByte"><byte>-1</byte></anyType><anyType xsi:nil="true"/><anyType xsi:type="xsd:QName" xmlns:q="urn:q">q:a</anyType>`)
	f.Add(``, `<a xmlns:p="urn:p" p:k="v">text</a>`)
	f.Add(`xsi:nil="true" xsi:type="xsd:int"`, "")
	f.Add(`xsi:type="OPCQuality"`, "")
	f.Add(`xsi:type="v:T" xmlns:p="urn:p"`, `<p:a xml:lang="de" xsi:type="p:U"/>`)
}

// comparable reports whether writing v keeps all of it. A time is written
// with milliseconds (see lexical), and a value kept as raw XML is written anew,
// without comments and with escapes of the encoder's choice; for those only
// the second round has to be exact.
func comparable(v xmlda.Value) bool {
	if v.IsUnknown() {
		return false
	}
	switch v.Type() {
	case xmlda.TypeDateTime, xmlda.TypeTime, xmlda.TypeDate:
		return false
	}
	if v.Kind() != xmlda.KindArray {
		return true
	}
	a, err := v.Array()
	if err != nil || a.ElemType() == xmlda.TypeDateTime {
		return false
	}
	items, err := a.Any()
	return err != nil || !slices.ContainsFunc(items, func(v xmlda.Value) bool { return !comparable(v) })
}

// FuzzValueCodec: a value the decoder accepts can be encoded, the result is
// namespace-well-formed, and reading it gives the same value, which encodes
// the same.
func FuzzValueCodec(f *testing.F) {
	valueSeeds(f)
	f.Fuzz(func(t *testing.T, attrs, content string) {
		doc := `<W xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + XSINamespace +
			`" xmlns:v="urn:v"><Items ItemName="i"><Value ` + attrs + `>` + content + `</Value></Items></W>`
		var got struct {
			Items []ItemValue `xml:"Items"`
		}
		if Decode([]byte(doc), &got) != nil {
			return
		}
		for _, it := range got.Items {
			if it.DecodeErr != nil || it.Value == nil {
				continue
			}
			first := encodeInResponse(t, *it.Value)
			if err := checkNamespaceWellFormed([]byte(first)); err != nil {
				t.Fatalf("%v:\n%s\nfrom %s", err, first, doc)
			}
			var back struct {
				Value ValueElement `xml:"Value"`
			}
			if err := Decode([]byte(first), &back); err != nil {
				t.Fatalf("decoding the output: %v\n%s\nfrom %s", err, first, doc)
			}
			second := encodeInResponse(t, back.Value.Value)
			if first != second {
				t.Fatalf("not stable:\n%s\n%s\nfrom %s", first, second, doc)
			}
			// NaN is unequal to itself.
			if !strings.Contains(first, "NaN") && comparable(*it.Value) && !back.Value.Value.Equal(*it.Value) {
				t.Fatalf("read back as another value:\n%s\nfrom %s", first, doc)
			}
		}
	})
}

// FuzzQualityCodec is FuzzValueCodec for the attributes of a Quality.
func FuzzQualityCodec(f *testing.F) {
	for _, s := range []string{
		"", `QualityField="good"`, `QualityField="badNotConnected" LimitField="high" VendorField="255"`,
		`QualityField="uncertainEUExceeded" LimitField="constant" VendorField="0"`, `VendorField="256"`,
		`LimitField="none" VendorField="+1"`, `QualityField=" good "`, `QualityField="" LimitField=""`,
		`QualityField="nonsense"`, `xmlns:o="urn:o" o:QualityField="bad"`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, attrs string) {
		var got struct {
			Quality []QualityElement `xml:"Quality"`
		}
		if Decode([]byte(`<W><Quality `+attrs+`/></W>`), &got) != nil {
			return
		}
		for _, q := range got.Quality {
			encode := func(q QualityElement) string {
				out, err := xml.Marshal(struct {
					XMLName xml.Name       `xml:"W"`
					Quality QualityElement `xml:"Quality"`
				}{Quality: q})
				if err != nil {
					t.Fatalf("an accepted quality cannot be encoded: %v (from %s)", err, attrs)
				}
				return string(out)
			}
			first := encode(q)
			var back struct {
				Quality QualityElement `xml:"Quality"`
			}
			if err := checkNamespaceWellFormed([]byte(first)); err != nil {
				t.Fatalf("%v: %s (from %s)", err, first, attrs)
			}
			if err := Decode([]byte(first), &back); err != nil {
				t.Fatalf("decoding the output: %v: %s (from %s)", err, first, attrs)
			}
			if second := encode(back.Quality); first != second {
				t.Fatalf("not stable: %s then %s (from %s)", first, second, attrs)
			}
		}
	})
}

// balanced reports whether every element opened in fragment is closed in
// it, and no other one. It then declares nothing for what follows it.
func balanced(fragment string) bool {
	d := xml.NewDecoder(strings.NewReader(fragment))
	depth := 0
	for depth >= 0 {
		tok, err := d.RawToken()
		if err != nil {
			return errors.Is(err, io.EOF) && depth == 0
		}
		switch tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return false
}

// carried reports whether value, written into an attribute, is read as
// itself.
func carried(value string) bool {
	var doc strings.Builder
	doc.WriteString(`<a v="`)
	_ = xml.EscapeText(&doc, []byte(value))
	doc.WriteString(`"/>`)
	var read struct {
		V string `xml:"v,attr"`
	}
	return xml.Unmarshal([]byte(doc.String()), &read) == nil && read.V == value
}

// FuzzQNameScope: a QName in a document whose declarations are known. A
// prefix in scope resolves to the namespace it was declared with, the
// innermost one; one that is not in scope is an error. A declaration on a
// sibling, which before may hold, is not in scope.
func FuzzQNameScope(f *testing.F) {
	for _, s := range []struct{ outer, before, mid, own, prefix string }{
		{`urn:a`, "", "", "", "p"},
		{`urn:a`, `<x xmlns:p="urn:other"/>`, "", "", "p"},
		{`urn:a`, `<x xmlns:p="urn:other"></x>`, "", "urn:own", "p"},
		{``, `<x xmlns:p="urn:other"/>`, "", "", "p"},
		{``, `<x xmlns:p="urn:other"/>`, "urn:mid", "", "p"},
		{`urn:a`, `<x xmlns:p="urn:other"/>`, "urn:mid", "", "p"},
		{`urn:a`, `<x xmlns="urn:other"/>`, "", "", ""},
		{`urn:a`, ``, "", "urn:own", ""},
		{`urn:a`, `<x xmlns:q="urn:b"><y xmlns:p="urn:c"/></x>`, "", "", "q"},
		{`urn:a`, ``, "urn:mid", "", "xml"},
		{``, ``, "", "", "xml"},
		{`http://www.w3.org/2000/xmlns/`, ``, "", "", "p"},
		{`0`, ``, "0", "0", "xml"},
		{`urn:a`, ``, "", "", "0"}, // no name
		{xmlNamespace, ``, "", xmlNamespace, "xml"},
		{xmlNamespace, ``, "", "", "p"},
	} {
		f.Add(s.outer, s.before, s.mid, s.own, s.prefix, "name")
	}
	f.Fuzz(func(t *testing.T, outer, before, mid, own, prefix, local string) {
		if strings.ContainsAny(prefix+local, ": \t\r\n<>&\"'/=") || local == "" || prefix == "xmlns" ||
			// The probe declares "own" itself.
			prefix == "own" || !balanced(before) ||
			// What XML cannot carry would be declared as something else.
			!carried(outer) || !carried(mid) || !carried(own) {
			return
		}
		decl := "xmlns"
		tag := local
		if prefix != "" {
			decl, tag = "xmlns:"+prefix, prefix+":"+local
		}
		attr := func(uri string) string {
			if uri == "" {
				return ""
			}
			var value strings.Builder
			_ = xml.EscapeText(&value, []byte(uri))
			return " " + decl + `="` + value.String() + `"`
		}
		doc := []byte(`<W` + attr(outer) + `>` + before + `<m` + attr(mid) + `>` +
			`<own:ResultProbe xmlns:own="urn:probe"` + attr(own) + ` ID="` + tag + `"><` + tag + `/></own:ResultProbe></m></W>`)
		var got struct {
			Probe []struct {
				ID string `xml:"ID,attr"`
			} `xml:"m>ResultProbe"`
		}
		parsed, err := NewDocument(doc)
		// "xml" and its namespace belong together, and nothing is bound to
		// that of "xmlns". A document that says otherwise is refused.
		for _, uri := range []string{outer, mid, own} {
			if uri != "" && ((prefix == "xml") != (uri == xmlNamespace) || uri == lexical.XMLNSNamespace) && err == nil {
				t.Fatalf("accepted though it binds %q to %q:\n%s", prefix, uri, doc)
			}
		}
		// The reading as plain strings refuses what is no document; before
		// may hold a probe of its own.
		if err != nil || parsed.Decode(&got) != nil || len(got.Probe) != 1 {
			return
		}
		// What is in scope at the probe: the innermost declaration.
		space := cmp.Or(own, mid, outer)
		if prefix == "xml" {
			space = xmlNamespace
		}
		var resolved struct {
			Errors []OPCError `xml:"m>ResultProbe"`
		}
		err = parsed.Decode(&resolved)
		// encoding/xml lets names pass that begin with a digit, for example.
		if space == "" || !lexical.IsQName(tag) {
			if err == nil {
				t.Fatalf("resolved to %+v though the prefix is not bound, or it is no name:\n%s", resolved.Errors, doc)
			}
			return
		}
		if err != nil || len(resolved.Errors) != 1 {
			t.Fatalf("%q is declared, but: %v, %+v\n%s", space, err, resolved.Errors, doc)
		}
		if got, want := resolved.Errors[0].ID, (xmlda.QName{Space: space, Local: local}); got.Space != want.Space || got.Local != want.Local {
			t.Fatalf("resolved to %+v, want %+v:\n%s", got, want, doc)
		}
	})
}

// namesOfEncodings is encodingNames, written a second time for the oracle.
var namesOfEncodings = func() map[string]string {
	m := map[string]string{}
	for encoding, names := range map[string]string{
		"utf8":    "utf-8 utf8 csutf8",
		"ascii":   "us-ascii ascii ansi_x3.4-1968 ansi_x3.4-1986 iso_646.irv:1991 iso646-us iso-ir-6 us ibm367 cp367 csascii",
		"latin1":  "iso-8859-1 iso_8859-1 iso_8859-1:1987 latin1 l1 iso-ir-100 ibm819 cp819 csisolatin1",
		"cp1252":  "windows-1252 cp1252 cswindows1252",
		"utf16":   "utf-16 csutf16",
		"utf16be": "utf-16be csutf16be",
		"utf16le": "utf-16le csutf16le",
	} {
		for _, name := range strings.Fields(names) {
			m[name] = encoding
		}
	}
	return m
}()

// cp1252High are the characters of the bytes 0x80 to 0x9F in Windows-1252.
var cp1252High = []rune("\u20ac\u0081\u201a\u0192\u201e\u2026\u2020\u2021\u02c6\u2030\u0160\u2039\u0152\u008d\u017d\u008f" +
	"\u0090\u2018\u2019\u201c\u201d\u2022\u2013\u2014\u02dc\u2122\u0161\u203a\u0153\u009d\u017e\u0178")

// encodeIn writes text in encoding; ok is false if it has a character that the
// encoding does not.
func encodeIn(encoding, text string) (out []byte, ok bool) {
	switch encoding {
	case "utf8":
		return []byte(text), utf8.ValidString(text)
	case "utf16be", "utf16le":
		var order binary.AppendByteOrder = binary.LittleEndian
		if encoding == "utf16be" {
			order = binary.BigEndian
		}
		for _, u := range utf16.Encode([]rune(text)) {
			out = order.AppendUint16(out, u)
		}
		return out, true
	}
	for _, r := range text {
		b := int(r)
		if encoding == "cp1252" && r >= 0x80 {
			if i := slices.Index(cp1252High, r); i >= 0 {
				b = 0x80 + i
			} else if r < 0xa0 {
				return nil, false
			}
		}
		if b > 0xff || encoding == "ascii" && b > 0x7f {
			return nil, false
		}
		out = append(out, byte(b))
	}
	return out, true
}

// declarationGrammar is XMLDecl of XML 1.0, for version 1.0, written a second
// time: the oracle for readXMLDeclaration.
var declarationGrammar = func() *regexp.Regexp {
	const s, eq = `[ \t\r\n]`, `[ \t\r\n]*=[ \t\r\n]*`
	quoted := func(v string) string { return `(?:"` + v + `"|'` + v + `')` }
	return regexp.MustCompile(`^<\?xml` + s + `+version` + eq + quoted(`1\.0`) +
		`(?:` + s + `+encoding` + eq + quoted(`([A-Za-z][A-Za-z0-9._-]*)`) + `)?` +
		`(?:` + s + `+standalone` + eq + quoted(`(?:yes|no)`) + `)?` + s + `*\?>`)
}()

// checkExact fails unless the accepted text doc is what raw says under EVERY
// encoding that is named for it: that of a byte-order mark or of UTF-16 first
// bytes, that of the XML declaration and those of the Content-Type; UTF-8 if
// there is none. It is checked by writing doc in the encoding again, which has
// to give the bytes of raw: nothing is replaced and nothing left out. What
// stands before is at most a byte-order mark and an XML declaration.
func checkExact(t *testing.T, raw []byte, charsets []string, doc []byte) {
	t.Helper()
	// What the first bytes say, and the text the declaration is read in.
	var named []string
	wide, bom, scan := "", "", string(raw)
	if looksLikeUTF16(raw) {
		wide = "utf16le"
		var order binary.ByteOrder = binary.LittleEndian
		if guessUTF16Endianness(raw) {
			wide, order = "utf16be", binary.BigEndian
		}
		if order.Uint16(raw) == 0xfeff {
			bom = string(raw[:2])
		}
		var units []uint16
		for i := 0; i+1 < len(raw); i += 2 {
			units = append(units, order.Uint16(raw[i:]))
		}
		named, scan = append(named, wide), string(utf16.Decode(units[len(bom)/2:]))
	} else if rest, ok := strings.CutPrefix(scan, string(utf8BOM)); ok {
		named, bom, scan = append(named, "utf8"), string(utf8BOM), rest
	}
	declaration := ""
	if rest, ok := strings.CutPrefix(scan, "<?xml"); ok && len(rest) > 0 && strings.IndexByte(" \t\r\n?", rest[0]) >= 0 {
		found := declarationGrammar.FindStringSubmatch(scan)
		if found == nil {
			t.Fatalf("accepted with a malformed XML declaration: %q", raw)
		}
		declaration = found[0]
		if label := found[1] + found[2]; label != "" {
			named = append(named, "name:"+label)
		}
	}
	for _, c := range charsets {
		named = append(named, "name:"+c)
	}
	if len(named) == 0 {
		named = []string{"utf8"}
	}
	for _, name := range named {
		encoding := name
		if label, ok := strings.CutPrefix(name, "name:"); ok {
			if encoding, ok = namesOfEncodings[strings.ToLower(label)]; !ok {
				t.Fatalf("accepted with the unknown name %q: %q", label, raw)
			}
		}
		if encoding == "utf16" {
			encoding = wide
		}
		if strings.HasPrefix(encoding, "utf16") && wide == "" {
			t.Fatalf("accepted as %s, but it is not UTF-16: %q", encoding, raw)
		}
		want, ok := encodeIn(encoding, declaration+string(doc))
		// A byte-order mark is no text in the encoding it belongs to, and
		// text in every other, so only that one can have been named.
		mark := bom
		if wide == "" && encoding != "utf8" {
			mark = ""
		}
		if !ok || string(raw) != mark+string(want) {
			t.Fatalf("read as %q, but that is not %q in %s (Content-Type charsets %q)", doc, raw, encoding, charsets)
		}
	}
}
