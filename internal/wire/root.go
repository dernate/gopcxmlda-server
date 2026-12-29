package wire

import (
	"bytes"
	"encoding/xml"
)

// maxRootSearch bounds how many bytes of a request RootNamespace looks at.
const maxRootSearch = 64 << 10

// RootNamespace returns the namespace of the root element of raw, a request
// that is not going to be read, for the SOAP version to answer it in; found is
// false if no start tag of a root element can be made out.
//
// It reads the head of raw as UTF-16 if the first bytes show that (a
// byte-order mark, XML 1.0 Appendix F), else as something that agrees with
// ASCII, skips what may stand before the root element, the XML declaration,
// comments, processing instructions and white space, and takes the namespace
// from the start tag. It does not ask whether the declaration or the header
// name the same encoding: in all of them the server reads, the names of SOAP
// are the same.
func RootNamespace(raw []byte) (namespace string, found bool) {
	head := raw[:min(len(raw), maxRootSearch)]
	if looksLikeUTF16(head) {
		head = decodeUTF16(head, guessUTF16Endianness(head))
	} else {
		head = bytes.TrimPrefix(head, utf8BOM)
	}
	for {
		head = bytes.TrimLeft(head, " \t\r\n")
		var end string
		switch {
		case bytes.HasPrefix(head, []byte("<!--")):
			head, end = head[len("<!--"):], "-->"
		case bytes.HasPrefix(head, []byte("<?")):
			head, end = head[len("<?"):], "?>"
		default:
			return startTagNamespace(head)
		}
		_, rest, closed := bytes.Cut(head, []byte(end))
		if !closed {
			return "", false
		}
		head = rest
	}
}

// startTagNamespace returns the namespace of the element whose start tag head
// begins with.
func startTagNamespace(head []byte) (string, bool) {
	if len(head) < 2 || head[0] != '<' || head[1] == '!' || head[1] == '/' {
		return "", false
	}
	// Characters of a single-byte encoding are none that the decoder takes.
	d := xml.NewDecoder(bytes.NewReader(bytes.ToValidUTF8(head, []byte("?"))))
	token, err := d.RawToken()
	start, ok := token.(xml.StartElement)
	if err != nil || !ok {
		return "", false
	}
	for _, a := range start.Attr {
		// The declaration of the root's prefix; without a prefix, that of the
		// default namespace.
		if start.Name.Space == "" && a.Name.Space == "" && a.Name.Local == "xmlns" ||
			start.Name.Space != "" && a.Name.Space == "xmlns" && a.Name.Local == start.Name.Space {
			return a.Value, true
		}
	}
	return "", true
}
