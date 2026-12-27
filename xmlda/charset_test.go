package xmlda

import (
	"errors"
	"strings"
	"testing"
)

// TestNewDocumentWithCharset pins what decides about the encoding: the
// bytes themselves, then the document's own declaration, then the transport,
// then XML's default.
func TestNewDocumentWithCharset(t *testing.T) {
	const latin1, utf8Bytes = "\xF6", "\xC3\xB6" // ö
	for name, tc := range map[string]struct{ prolog, charset, text, want string }{
		"charset only":                 {``, "ISO-8859-1", latin1, "ö"},
		"charset, unspecific prolog":   {`<?xml version="1.0"?>`, "iso-8859-1", latin1, "ö"},
		"charset windows-1252":         {``, "windows-1252", "\x80", "€"},
		"declaration beats charset":    {`<?xml version="1.0" encoding="ISO-8859-1"?>`, "utf-8", latin1, "ö"},
		"declared UTF-8 beats charset": {`<?xml version="1.0" encoding="utf-8"?>`, "ISO-8859-1", utf8Bytes, "ö"},
		"mark beats charset":           {"\xEF\xBB\xBF", "ISO-8859-1", utf8Bytes, "ö"},
		"no charset":                   {``, "", utf8Bytes, "ö"},
		"US-ASCII is UTF-8":            {``, "us-ascii", utf8Bytes, "ö"},
		"unknown charset":              {``, "shift_jis", utf8Bytes, "ö"},
		"UTF-16 in name only":          {``, "utf-16", utf8Bytes, "ö"},
		"ISO-8859-1 keeps C1":          {``, "ISO-8859-1", "\x85", "\u0085"},
	} {
		doc, err := NewDocumentWithCharset([]byte(tc.prolog+"<a>"+tc.text+"</a>"), tc.charset, DocumentLimits{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got string
		if err := doc.Decode(&got); err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}
	if _, err := NewDocumentWithCharset([]byte("<a>\xF6</a>"), "", DocumentLimits{}); err == nil {
		t.Error("bytes that are not UTF-8 were accepted without a statement about the encoding")
	}
	// The limit is about the size after transcoding, whoever named the encoding.
	doc := []byte("<a>" + strings.Repeat("\x80", 100) + "</a>")
	if _, err := NewDocumentWithCharset(doc, "windows-1252", DocumentLimits{MaxSize: 306}); err == nil {
		t.Error("a document of 307 bytes in UTF-8 passed a limit of 306")
	}
	if _, err := NewDocumentWithCharset(doc, "windows-1252", DocumentLimits{MaxSize: 307}); err != nil {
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
	_, err := NewDocumentWithCharset(doc, "iso_8859_1", DocumentLimits{MaxItems: 2})
	var refused *DocumentError
	var tooMany *TooManyItemsError
	if !errors.As(err, &refused) || !errors.As(err, &tooMany) || !strings.Contains(err.Error(), "read as ISO-8859-1") {
		t.Errorf("got %v", err)
	}
}
