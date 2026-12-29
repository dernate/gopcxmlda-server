package wire

import (
	"bytes"
	"encoding/xml"
)

// maxRootSearch bounds how many bytes of a request RootName looks at.
const maxRootSearch = 64 << 10

// RootName returns the name of the root element of raw, a request that is
// refused, for the SOAP version to answer it in; found is false if no start tag
// of a root element can be made out. Space is the namespace, "" if there is
// none, and the prefix if the root element does not declare it, as
// encoding/xml has it.
//
// It reads the head of raw as UTF-16 if the first bytes show that (a
// byte-order mark, XML 1.0 Appendix F), else as something that agrees with
// ASCII, skips what may stand before the root element, the XML declaration,
// comments, processing instructions, a document type declaration (or another
// declaration "<!…>", but not "<!>", "<!-x>" or a section "<![…]]>") and the
// white space of XML, and takes the name from the start tag. It does not ask
// whether the declaration or the header name the same encoding: in all of them
// the server reads, the names of SOAP are the same.
func RootName(raw []byte) (name xml.Name, found bool) {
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
		case bytes.HasPrefix(head, []byte("<!")) && !bytes.HasPrefix(head, []byte("<![")):
			// A document type declaration. No other "<!" is well-formed here,
			// but the scan of a document passes over all of them, and every
			// refusal of one request has to find the same root. The decoder
			// knows where it ends, as far as quotes, comments and the
			// declarations within go, which can hold a ">". It does not know
			// processing instructions there: a ">" in one can end the
			// declaration too early, and a start tag that follows in the
			// instruction is then taken for the root, here and by the scan.
			// Such a request is refused in any case; only the SOAP version of
			// the fault can be that of this tag.
			d := xml.NewDecoder(bytes.NewReader(head))
			if _, err := d.RawToken(); err != nil {
				return xml.Name{}, false
			}
			head = head[d.InputOffset():]
			continue
		default:
			return startTagName(head)
		}
		_, rest, closed := bytes.Cut(head, []byte(end))
		if !closed {
			return xml.Name{}, false
		}
		head = rest
	}
}

// startTagName returns the name of the element whose start tag head begins
// with.
func startTagName(head []byte) (xml.Name, bool) {
	if len(head) < 2 || head[0] != '<' || head[1] == '!' || head[1] == '/' {
		return xml.Name{}, false
	}
	// Characters of a single-byte encoding are none that the decoder takes.
	d := xml.NewDecoder(bytes.NewReader(bytes.ToValidUTF8(head, []byte("?"))))
	token, err := d.RawToken()
	start, ok := token.(xml.StartElement)
	if err != nil || !ok {
		return xml.Name{}, false
	}
	for _, a := range start.Attr {
		// The declaration of the root's prefix; without a prefix, that of the
		// default namespace.
		if start.Name.Space == "" && a.Name.Space == "" && a.Name.Local == "xmlns" ||
			start.Name.Space != "" && a.Name.Space == "xmlns" && a.Name.Local == start.Name.Space {
			return xml.Name{Space: a.Value, Local: start.Name.Local}, true
		}
	}
	return start.Name, true
}
