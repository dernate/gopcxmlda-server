package xmlda

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// utf8BOM is the UTF-8 encoding of the byte-order mark. XML 1.0 §4.3.3
// allows it in front of a document, as an encoding signature that is part
// of neither the markup nor the character data.
var utf8BOM = []byte("\xEF\xBB\xBF")

// normalizeDocument returns the document in raw as UTF-8 without
// byte-order mark and without XML declaration. It is the only place in
// this package that interprets a declared encoding, and it does so at most
// once per document.
//
// Leaving that to encoding/xml's CharsetReader hook is not safe. The
// decoder calls the hook for EVERY <?xml … encoding="…"?> it meets,
// wherever it stands, and hands it the rest of the document each time. An
// ISO-8859-1 pass turns every non-ASCII byte into two, so k declarations
// turned one byte into 2^k: a request of 2 KB exhausted the memory of the
// process, which no recover can catch.
//
// With the declaration consumed here, every one the decoder still meets is
// one the XML grammar does not allow (XML 1.0 §2.8: a declaration can only
// be the very first thing in a document), and the decoders reject it — see
// newDecoder and buildPrefixTable.
//
// maxSize bounds the size of the result, which can be up to twice that of
// raw; zero or less disables the check.
func normalizeDocument(raw []byte, maxSize int64) ([]byte, error) {
	// The byte-order mark, or the bytes themselves, already settle the
	// encoding in these two cases. The label is then redundant — and in a
	// UTF-16 document it could not even be read before transcoding.
	knownEncoding := false
	switch {
	case looksLikeUTF16(raw):
		raw, knownEncoding = decodeUTF16(raw, guessUTF16Endianness(raw)), true
	case bytes.HasPrefix(raw, utf8BOM):
		raw, knownEncoding = raw[len(utf8BOM):], true
	}
	length, label, err := readXMLDeclaration(raw)
	if err != nil {
		return nil, err
	}
	raw = raw[length:]
	if label != "" && !knownEncoding {
		if strings.HasPrefix(normalizeCharsetLabel(label), "utf16") {
			return nil, fmt.Errorf("xmlda: the document declares encoding %q but is not encoded in it", label)
		}
		r, err := newCharsetReader(label, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		if raw, err = io.ReadAll(r); err != nil {
			return nil, err
		}
	}
	if maxSize > 0 && int64(len(raw)) > maxSize {
		return nil, &DocumentTooLargeError{Size: int64(len(raw)), Limit: maxSize}
	}
	return raw, nil
}

// DocumentTooLargeError reports a document larger than
// DocumentLimits.MaxSize.
type DocumentTooLargeError struct {
	Size, Limit int64 // bytes, in UTF-8
}

// Error implements the error interface.
func (e *DocumentTooLargeError) Error() string {
	return fmt.Sprintf("xmlda: the document has %d bytes once decoded to UTF-8, more than the maximum of %d", e.Size, e.Limit)
}

// readXMLDeclaration reports the length of the XML declaration raw begins
// with, zero if there is none, and the encoding it names, "" if it names
// none or UTF-8.
//
// The declaration alone is given to encoding/xml, so that what counts as
// one, and the check of its version, stay exactly the decoder's own.
func readXMLDeclaration(raw []byte) (length int, label string, err error) {
	if !bytes.HasPrefix(raw, []byte("<?xml")) {
		return 0, "", nil
	}
	end := bytes.Index(raw, []byte("?>"))
	if end < 0 {
		return 0, "", nil // the decoder reports the unterminated instruction
	}
	length = end + len("?>")
	d := xml.NewDecoder(bytes.NewReader(raw[:length]))
	d.CharsetReader = func(l string, _ io.Reader) (io.Reader, error) {
		label = l
		return strings.NewReader(""), nil
	}
	tok, err := d.RawToken()
	if err != nil {
		return 0, "", fmt.Errorf("xmlda: reading the XML declaration: %w", err)
	}
	if pi, ok := tok.(xml.ProcInst); !ok || pi.Target != "xml" {
		return 0, "", nil // e.g. <?xml-stylesheet …?>
	}
	return length, label, nil
}

// errMisplacedDeclaration reports an XML declaration anywhere but at the
// start of the document, which XML 1.0 §2.8 does not allow. See
// normalizeDocument for why it must never be honored.
var errMisplacedDeclaration = errors.New("xmlda: XML declaration not at the start of the document")

// refuseCharset is the xml.Decoder.CharsetReader of every decoder in this
// package. normalizeDocument has consumed the only legal declaration
// before a decoder sees the document.
func refuseCharset(string, io.Reader) (io.Reader, error) {
	return nil, errMisplacedDeclaration
}

// newCharsetReader returns a reader that yields input, encoded in the
// encoding label names, as UTF-8. Its only caller is normalizeDocument.
//
// Without it, encoding/xml refuses any document whose declaration names
// an encoding other than UTF-8 — including ISO-8859-1, which legacy
// industrial clients (and anything speaking Windows code pages) still
// emit for item names carrying umlauts. The refusal surfaced as a
// transport-level fault quoting a Go-internal message, which is neither
// conformant nor diagnosable.
//
// Only the encodings a real OPC XML-DA peer sends are supported, and each
// is transcoded to UTF-8 up front rather than streamed: request bodies are
// already fully buffered by the time they reach a decoder, so there is
// nothing to gain from streaming and a single conversion keeps the
// mapping tables trivial. An unknown label is still an error — this is a
// tolerance for encodings that exist, not a guess at bytes.
func newCharsetReader(label string, input io.Reader) (io.Reader, error) {
	raw, err := io.ReadAll(input)
	if err != nil {
		return nil, fmt.Errorf("xmlda: reading %s-encoded document: %w", label, err)
	}
	switch normalizeCharsetLabel(label) {
	case "utf8":
		return bytes.NewReader(raw), nil
	case "utf16":
		return bytes.NewReader(decodeUTF16(raw, guessUTF16Endianness(raw))), nil
	case "utf16be":
		return bytes.NewReader(decodeUTF16(raw, true)), nil
	case "utf16le":
		return bytes.NewReader(decodeUTF16(raw, false)), nil
	case "iso88591", "windows1252", "usascii":
		// Windows-1252 differs from Latin-1 only in 0x80-0x9F, a range
		// that holds no character any conforming XML document needs; both
		// are decoded as Latin-1, which maps every byte to the code point
		// of the same value.
		return bytes.NewReader(decodeLatin1(raw)), nil
	default:
		return nil, fmt.Errorf("xmlda: unsupported character encoding %q "+
			"(supported: UTF-8, UTF-16, ISO-8859-1, Windows-1252, US-ASCII)", label)
	}
}

// looksLikeUTF16 reports whether raw carries a UTF-16 byte-order mark, or
// — for the BOM-less form — begins with the NUL byte that an ASCII '<'
// takes in either UTF-16 order.
//
// It has to be asked before the bytes reach encoding/xml: the decoder
// reads the encoding out of the XML declaration, and in a UTF-16 document
// that declaration is UTF-16 too. XML 1.0 §4.3.3 anticipates this, which
// is why it requires UTF-16 documents to be recognizable from their
// byte-order mark.
func looksLikeUTF16(raw []byte) bool {
	if len(raw) < 4 {
		return false
	}
	switch {
	case raw[0] == 0xFF && raw[1] == 0xFE:
		return true
	case raw[0] == 0xFE && raw[1] == 0xFF:
		return true
	case raw[0] == 0x00 && raw[1] == '<':
		return true // big-endian, no BOM
	case raw[0] == '<' && raw[1] == 0x00:
		return true // little-endian, no BOM
	}
	return false
}

// normalizeCharsetLabel folds an encoding label to a comparable form:
// lowercase, with separators removed, so "ISO-8859-1", "iso_8859_1" and
// "iso88591" are one label.
func normalizeCharsetLabel(label string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(label) {
		switch r {
		case '-', '_', ' ', ':':
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// guessUTF16Endianness reads a byte-order mark, defaulting to big-endian
// as XML 1.0 §4.3.3 prescribes for UTF-16 without one.
func guessUTF16Endianness(raw []byte) bool {
	if len(raw) >= 2 {
		switch {
		case raw[0] == 0xFF && raw[1] == 0xFE:
			return false // little-endian BOM
		case raw[0] == 0xFE && raw[1] == 0xFF:
			return true // big-endian BOM
		case raw[0] == 0x00:
			// No BOM, but a leading NUL byte can only be the high half of
			// an ASCII character in big-endian order.
			return true
		case len(raw) >= 2 && raw[1] == 0x00:
			return false
		}
	}
	return true
}

// decodeUTF16 transcodes raw to UTF-8, dropping a leading BOM. An odd
// trailing byte is ignored rather than fatal: it can only be a truncated
// document, which the XML parser then reports in its own terms.
func decodeUTF16(raw []byte, bigEndian bool) []byte {
	if len(raw) >= 2 && ((raw[0] == 0xFF && raw[1] == 0xFE) || (raw[0] == 0xFE && raw[1] == 0xFF)) {
		raw = raw[2:]
	}
	units := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		if bigEndian {
			units = append(units, uint16(raw[i])<<8|uint16(raw[i+1]))
		} else {
			units = append(units, uint16(raw[i+1])<<8|uint16(raw[i]))
		}
	}
	return []byte(string(utf16.Decode(units)))
}

// decodeLatin1 transcodes ISO-8859-1 to UTF-8. Every byte is the code
// point of the same value, which is what makes the mapping table
// unnecessary.
func decodeLatin1(raw []byte) []byte {
	out := make([]byte, 0, len(raw)+len(raw)/4)
	var buf [utf8.UTFMax]byte
	for _, b := range raw {
		n := utf8.EncodeRune(buf[:], rune(b))
		out = append(out, buf[:n]...)
	}
	return out
}
