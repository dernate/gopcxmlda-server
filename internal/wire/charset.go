package wire

import (
	"bytes"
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
// charset is the encoding the transport named, "" if none. It only counts if
// the document itself says nothing about its encoding, and only for the
// encodings that ASCII, and with it nearly every request, looks the same in:
// anything else it could name is either visible in the bytes (UTF-16) or
// unknown, and then XML's default, UTF-8, stays in place. That the document
// is asked first is a deliberate choice of tolerance: HTTP libraries add a
// charset without looking at the document, whose author knew the encoding.
//
// maxSize bounds the size of the result, which can be up to three times that
// of raw; zero or less disables the check.
//
// use tells what charset did, also next to an error, and whether raw has bytes
// that are not legal in its encoding. The document is converted all the same,
// for the SOAP version to answer in; the caller has to refuse it then.
func normalizeDocument(raw []byte, charset string, maxSize int64) (doc []byte, use charsetUse, err error) {
	// The byte-order mark, or the bytes themselves, already settle the
	// encoding in these two cases. The label is then redundant — and in a
	// UTF-16 document it could not even be read before transcoding.
	knownEncoding := false
	switch {
	case looksLikeUTF16(raw):
		bigEndian := guessUTF16Endianness(raw)
		if !isUTF16(raw, bigEndian) {
			use.invalid = "UTF-16"
		}
		raw, knownEncoding = decodeUTF16(raw, bigEndian), true
	case bytes.HasPrefix(raw, utf8BOM):
		raw, knownEncoding = raw[len(utf8BOM):], true
	}
	length, label, err := readXMLDeclaration(raw)
	if err != nil {
		return nil, use, err
	}
	raw = raw[length:]
	if label == "" && !knownEncoding {
		switch normalizeCharsetLabel(charset) {
		case "iso88591":
			label = "ISO-8859-1"
		case "windows1252":
			label = "Windows-1252"
		}
		if label != "" && bytes.ContainsFunc(raw, func(r rune) bool { return r >= utf8.RuneSelf }) {
			use = charsetUse{name: label, doubtful: utf8.Valid(raw)}
		}
	}
	if label != "" && !knownEncoding {
		if strings.HasPrefix(normalizeCharsetLabel(label), "utf16") {
			return nil, use, fmt.Errorf("xmlda: the document declares encoding %q but is not encoded in it", label)
		}
		// US-ASCII ends at 0x7F; the others decoded here have a character for
		// every byte.
		if normalizeCharsetLabel(label) == "usascii" && bytes.IndexFunc(raw, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
			use.invalid = "US-ASCII"
		}
		r, err := newCharsetReader(label, bytes.NewReader(raw))
		if err != nil {
			return nil, use, err
		}
		if raw, err = io.ReadAll(r); err != nil {
			return nil, use, err
		}
	}
	if use.name != "" && bytes.ContainsFunc(raw, func(r rune) bool { return 0x80 <= r && r <= 0x9F }) {
		use.doubtful = true
	}
	if maxSize > 0 && int64(len(raw)) > maxSize {
		return nil, use, &DocumentTooLargeError{Size: int64(len(raw)), Limit: maxSize}
	}
	return raw, use, nil
}

// charsetUse is what the transport's charset meant for a document.
type charsetUse struct {
	// name is the encoding the document was read in because of it; "" if
	// something else decided, or if the document is ASCII and it made no
	// difference.
	name string
	// doubtful reports that the encoding is probably another one: the
	// document is valid UTF-8, which text in a single-byte encoding hardly
	// ever is by accident, or it has control characters now (U+0080 to
	// U+009F), which no text contains.
	doubtful bool
	// invalid names the encoding of a document that has bytes which are not
	// legal in it, so that the conversion is not exact; "" otherwise.
	invalid string
}

// explain adds to err, which reading the document led to, how it was read.
func (u charsetUse) explain(err error) error {
	if u.name == "" {
		return err
	}
	return fmt.Errorf("%w (the document was read as %s, as its Content-Type header says)", err, u.name)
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
// none.
//
// It reads the declaration by the grammar of XML 1.0 §2.8 and §4.3.3:
//
//	XMLDecl ::= '<?xml' VersionInfo EncodingDecl? SDDecl? S? '?>'
//
// What begins like a declaration and does not match is an error, never a
// document without one: its encoding would be guessed against what the
// sender wrote. encoding/xml cannot be asked — it looks for the literal
// "encoding=" and overlooks the white space XML allows around the "=".
func readXMLDeclaration(raw []byte) (length int, label string, err error) {
	rest, ok := bytes.CutPrefix(raw, []byte("<?xml"))
	// <?xml-stylesheet …?> and the like are other instructions.
	if !ok || len(rest) == 0 || !isXMLSpace(rest[0]) && rest[0] != '?' {
		return 0, "", nil
	}
	d := declarationReader{rest: rest}
	version, found := d.pseudoAttribute("version")
	if !found {
		d.fail("it does not begin with the version")
	} else if !isVersionNum(version) {
		d.fail("%q is no version number", version)
	} else if version != "1.0" && d.err == nil {
		// Worded as encoding/xml words it.
		d.err = fmt.Errorf("xmlda: unsupported version %q; only version 1.0 is supported", version)
	}
	if name, found := d.pseudoAttribute("encoding"); found {
		if !isEncName(name) {
			d.fail("%q is no encoding name", name)
		}
		label = name
	}
	if standalone, found := d.pseudoAttribute("standalone"); found && standalone != "yes" && standalone != "no" {
		d.fail("standalone is %q, neither yes nor no", standalone)
	}
	d.skipSpace()
	after, closed := bytes.CutPrefix(d.rest, []byte("?>"))
	if !closed {
		d.fail(`expected encoding, standalone or "?>" at this place`)
	}
	if d.err != nil {
		return 0, "", d.err
	}
	return len(raw) - len(after), label, nil
}

// declarationReader reads the pseudo-attributes of an XML declaration and
// keeps the first error.
type declarationReader struct {
	rest []byte
	err  error
}

func (d *declarationReader) fail(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf("xmlda: XML declaration: "+format, args...)
	}
}

func (d *declarationReader) skipSpace() (skipped bool) {
	for len(d.rest) > 0 && isXMLSpace(d.rest[0]) {
		d.rest, skipped = d.rest[1:], true
	}
	return skipped
}

// pseudoAttribute consumes S name Eq and a quoted value, if name comes next.
func (d *declarationReader) pseudoAttribute(name string) (value string, found bool) {
	before := d.rest
	if d.err != nil || !d.skipSpace() || !bytes.HasPrefix(d.rest, []byte(name)) {
		d.rest = before
		return "", false
	}
	d.rest = d.rest[len(name):]
	d.skipSpace()
	if len(d.rest) == 0 || d.rest[0] != '=' {
		d.fail(`%s is not followed by "="`, name)
		return "", false
	}
	d.rest = d.rest[1:]
	d.skipSpace()
	if len(d.rest) == 0 || d.rest[0] != '"' && d.rest[0] != '\'' {
		d.fail("the value of %s is not quoted", name)
		return "", false
	}
	end := bytes.IndexByte(d.rest[1:], d.rest[0])
	if end < 0 {
		d.fail("the value of %s does not end", name)
		return "", false
	}
	value, d.rest = string(d.rest[1:1+end]), d.rest[end+2:]
	return value, true
}

// isXMLSpace reports whether c is white space, the S of XML 1.0 [3].
func isXMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

// isVersionNum is VersionNum ::= '1.' [0-9]+.
func isVersionNum(s string) bool {
	digits, ok := strings.CutPrefix(s, "1.")
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// isEncName is EncName ::= [A-Za-z] ([A-Za-z0-9._] | '-')*.
func isEncName(s string) bool {
	for i, c := range []byte(s) {
		letter := 'a' <= c|0x20 && c|0x20 <= 'z'
		if !letter && (i == 0 || !('0' <= c && c <= '9' || c == '.' || c == '_' || c == '-')) {
			return false
		}
	}
	return s != ""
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
	case "iso88591", "usascii":
		return bytes.NewReader(decodeSingleByte(raw, nil)), nil
	case "windows1252":
		return bytes.NewReader(decodeSingleByte(raw, &windows1252)), nil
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

// isUTF16 reports whether raw is UTF-16: two bytes each, and every surrogate
// one of a pair. decodeUTF16 puts U+FFFD for another and drops an odd byte.
func isUTF16(raw []byte, bigEndian bool) bool {
	if len(raw)%2 != 0 {
		return false
	}
	msb := 0 // where in a unit its more significant byte is
	if !bigEndian {
		msb = 1
	}
	high := false // the unit before was a high surrogate
	for i := 0; i < len(raw); i += 2 {
		b := raw[i+msb]
		if isLow := b >= 0xDC && b <= 0xDF; isLow != high {
			return false
		}
		high = b >= 0xD8 && b <= 0xDB
	}
	return !high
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

// windows1252 holds the characters of the bytes 0x80 to 0x9F in
// Windows-1252, the only ones in which it differs from ISO-8859-1. The five
// bytes it does not assign stand for the control characters of the same
// value, as they do in ISO-8859-1.
var windows1252 = [32]rune{
	'€', 0x81, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0x8D, 'Ž', 0x8F,
	0x90, '‘', '’', '“', '”', '•', '–', '—', '\u02DC', '™', 'š', '›', 'œ', 0x9D, 'ž', 'Ÿ',
}

// decodeSingleByte transcodes raw to UTF-8 from ISO-8859-1, where every byte
// is the code point of the same value. If c1 is set, it replaces those of
// the bytes 0x80 to 0x9F.
func decodeSingleByte(raw []byte, c1 *[32]rune) []byte {
	out := make([]byte, 0, len(raw)+len(raw)/4)
	for _, b := range raw {
		r := rune(b)
		if c1 != nil && 0x80 <= b && b <= 0x9F {
			r = c1[b-0x80]
		}
		out = utf8.AppendRune(out, r)
	}
	return out
}
