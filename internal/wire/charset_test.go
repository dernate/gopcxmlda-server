package wire

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

// TestNewDocumentWithCharset pins the rule about the encoding: every name is
// known, the document is the same text under each of them, and it is UTF-8 if
// there is none. "" for want: refused.
func TestNewDocumentWithCharset(t *testing.T) {
	const latin1, utf8Bytes = "\xF6", "\xC3\xB6" // ö
	for name, tc := range map[string]struct{ prolog, charset, text, want string }{
		"charset only":                   {``, "ISO-8859-1", latin1, "ö"},
		"charset, unspecific prolog":     {`<?xml version="1.0"?>`, "iso-8859-1", latin1, "ö"},
		"charset windows-1252":           {``, "windows-1252", "\x80", "€"},
		"declaration against charset":    {`<?xml version="1.0" encoding="ISO-8859-1"?>`, "utf-8", latin1, ""},
		"declaration and charset, ASCII": {`<?xml version="1.0" encoding="ISO-8859-1"?>`, "utf-8", "o", "o"},
		"declared UTF-8 against charset": {`<?xml version="1.0" encoding="utf-8"?>`, "ISO-8859-1", utf8Bytes, ""},
		"mark against charset":           {"\xEF\xBB\xBF", "ISO-8859-1", utf8Bytes, ""},
		"mark and charset":               {"\xEF\xBB\xBF", "utf-8", utf8Bytes, "ö"},
		"no charset":                     {``, "", utf8Bytes, "ö"},
		"UTF-8 is not US-ASCII":          {``, "us-ascii", utf8Bytes, ""},
		"unknown charset":                {``, "shift_jis", "o", ""},
		"UTF-16 in name only":            {``, "utf-16", utf8Bytes, ""},
		"ISO-8859-1 keeps C1":            {``, "ISO-8859-1", "\x85", "\u0085"},
	} {
		var charsets []string
		if tc.charset != "" {
			charsets = []string{tc.charset}
		}
		doc, err := NewDocumentWithCharset([]byte(tc.prolog+"<a>"+tc.text+"</a>"), charsets, DocumentLimits{})
		if err != nil || tc.want == "" {
			if (err == nil) != (tc.want != "") {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		var got string
		if err := doc.Decode(&got); err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}
	if _, err := NewDocumentWithCharset([]byte("<a>\xF6</a>"), nil, DocumentLimits{}); err == nil {
		t.Error("bytes that are not UTF-8 were accepted without a statement about the encoding")
	}
	// The limit is about the size after transcoding, whoever named the encoding.
	doc := []byte("<a>" + strings.Repeat("\x80", 100) + "</a>")
	if _, err := NewDocumentWithCharset(doc, []string{"windows-1252"}, DocumentLimits{MaxSize: 306}); err == nil {
		t.Error("a document of 307 bytes in UTF-8 passed a limit of 306")
	}
	if _, err := NewDocumentWithCharset(doc, []string{"windows-1252"}, DocumentLimits{MaxSize: 307}); err != nil {
		t.Error(err)
	}
}

// TestWindows1252 checks the bytes 0x80 to 0x9F, which used to become
// control characters. The order is that of the code page.
func TestWindows1252(t *testing.T) {
	var in []byte
	for b := 0x80; b <= 0x9F; b++ {
		in = append(in, byte(b))
	}
	want := "€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—\u02dc™š›œ\u009džŸ"
	doc := `<?xml version="1.0" encoding="windows-1252"?><a>` + string(in) + "\xA0\xFC</a>"
	var got string
	if err := Decode([]byte(doc), &got); err != nil || got != want+"\u00a0ü" {
		t.Errorf("got %q, %v; want %q", got, err, want+"\u00a0ü")
	}
}

// TestDocumentCharset_Explained: a refusal keeps its type when it also says
// how the document was read.
func TestDocumentCharset_Explained(t *testing.T) {
	doc := []byte("<Envelope><Body><Read a=\"\xF6\"><ItemList>" + strings.Repeat("<Items/>", 3) + "</ItemList></Read></Body></Envelope>")
	_, err := NewDocumentWithCharset(doc, []string{"iso_8859-1"}, DocumentLimits{MaxItems: 2})
	var refused *DocumentError
	var tooMany *TooManyItemsError
	if !errors.As(err, &refused) || !errors.As(err, &tooMany) || !strings.Contains(err.Error(), "read as ISO-8859-1") {
		t.Errorf("got %v", err)
	}
}

// TestNormalizeDocument_Memory: however often an encoding is named, deciding
// about it takes a small multiple of the request, not one decoding for each
// name.
func TestNormalizeDocument_Memory(t *testing.T) {
	text := "<a>" + strings.Repeat("text with an ü and a € ", 40_000) + "</a>"
	wide := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(`<?xml version="1.0" encoding="UTF-16"?>` + text)) {
		wide = append(wide, byte(u), byte(u>>8))
	}
	ascii := []byte("<a>" + strings.Repeat("a", 1<<20) + "</a>")
	latin1 := []byte("<a>" + strings.Repeat("\xfc", 1<<20) + "</a>")
	for name, c := range map[string]struct {
		raw      []byte
		charsets []string
		most     float64 // times the request
		refused  bool
	}{
		"UTF-16":            {wide, []string{"utf-16"}, 2, false},
		"UTF-16, all names": {wide, []string{"utf-16", "utf-16le", "csutf16", "csutf16le"}, 2, false},
		"ASCII, all names":  {ascii, []string{"utf-8", "us-ascii", "latin1", "cp1252"}, 0.1, false},
		// ISO-8859-1 and Windows-1252 give the same text, each twice the request.
		"two single bytes":             {latin1, []string{"latin1", "cp1252", "l1"}, 4.5, false},
		"nothing after the first miss": {latin1, []string{"utf-8", "latin1", "cp1252"}, 0.1, true},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, use, err := normalizeDocument(c.raw, c.charsets, 0)
		runtime.ReadMemStats(&after)
		if err != nil || (use.refusal != nil) != c.refused {
			t.Fatalf("%s: %v, %v", name, err, use.refusal)
		}
		if got := float64(after.TotalAlloc-before.TotalAlloc) / float64(len(c.raw)); got > c.most {
			t.Errorf("%s: %.2f times the request was allocated, at most %v", name, got, c.most)
		}
	}
}

// TestDecodeUTF16_AsTheStandardLibrary: surrogates in every order, paired and
// not.
func TestDecodeUTF16_AsTheStandardLibrary(t *testing.T) {
	set := []uint16{'a', 0xfc, 0x20ac, 0xd7ff, 0xd800, 0xdbff, 0xdc00, 0xdfff, 0xe000, 0xfffd}
	for _, a := range set {
		for _, b := range set {
			for _, c := range set {
				units := []uint16{a, b, c}
				var raw []byte
				for _, u := range units {
					raw = append(raw, byte(u), byte(u>>8))
				}
				if got, want := string(decodeUTF16(raw, false)), string(utf16.Decode(units)); got != want {
					t.Errorf("%04x: %q, want %q", units, got, want)
				}
			}
		}
	}
}
