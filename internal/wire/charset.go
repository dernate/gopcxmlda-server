package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
)

// utf8BOM is the UTF-8 encoding of the byte-order mark. XML 1.0 §4.3.3
// allows it in front of a document, as an encoding signature that is part
// of neither the markup nor the character data.
var utf8BOM = []byte("\xEF\xBB\xBF")

// normalizeDocument returns the document in raw as UTF-8 without
// byte-order mark and without XML declaration. It is the only place in
// this package that decides about the encoding, and it decodes raw at most
// once for each encoding, never what it has decoded, and no further than to
// the first refusal. It holds two decodings at once at most. A document in
// ASCII can be gone through four times, once for each of UTF-8, US-ASCII,
// ISO-8859-1 and Windows-1252, without a copy of it; any other three times at
// most.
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
// The rule. Up to three things name the encoding: a byte-order mark (or,
// for UTF-16, the first bytes, XML 1.0 Appendix F), the XML declaration,
// and the transport, in charsets: the charset parameters of the
// Content-Type. Every name has to be one of encodingNames. raw is decoded
// under each encoding that is named; if all succeed and give the same
// text, that is the document. None goes before another: whichever was
// chosen, the text could be one the sender did not mean. If nothing names
// an encoding, it is UTF-8.
//
// maxSize bounds the size of the result, which can be up to three times that
// of raw; zero or less disables the check.
//
// use.refusal says why raw is refused by the rule. There is a document all
// the same then, for the SOAP version to answer in; the caller has to refuse
// it. err is for what leaves none.
func normalizeDocument(raw []byte, charsets []string, maxSize int64) (doc []byte, use charsetUse, err error) {
	var named []namedEncoding
	// UTF-16 without a byte order is in the one the first bytes show.
	wide := looksLikeUTF16(raw)
	shown := encUTF16LE
	if wide && guessUTF16Endianness(raw) {
		shown = encUTF16BE
	}
	name := func(e encoding, by string) {
		if e == encUTF16 {
			e = shown
		}
		if !slices.ContainsFunc(named, func(n namedEncoding) bool { return n.e == e }) {
			named = append(named, namedEncoding{e, by})
		}
	}
	// scan is raw as far as its first bytes tell how to read it: what the
	// declaration and, of a refused document, the Envelope are taken from.
	scan, marked := raw, false
	switch {
	case wide:
		name(shown, "its first bytes")
		scan = decodeUTF16(raw, shown == encUTF16BE)
	case bytes.HasPrefix(raw, utf8BOM):
		name(encUTF8, "its byte-order mark")
		scan, marked = raw[len(utf8BOM):], true
	}
	length, label, err := readXMLDeclaration(scan)
	if err != nil {
		return nil, use, err
	}
	refuse := func(err error) {
		if use.refusal == nil {
			use.refusal = err
		}
	}
	lookup := func(label, by string) {
		e, known := encodingNames[strings.ToLower(label)]
		switch {
		case !known:
			refuse(fmt.Errorf("xmlda: unsupported character encoding %q in %s "+
				"(supported: UTF-8, UTF-16, ISO-8859-1, Windows-1252, US-ASCII)", lexical.Shortened(label), by))
		case e.isUTF16() && !wide:
			refuse(fmt.Errorf("xmlda: %s names %s, but the document is not encoded in UTF-16", by, e))
		default:
			name(e, by)
		}
	}
	if label != "" {
		lookup(label, "its XML declaration")
	}
	byTransportOnly := !wide && !marked && len(named) == 0
	for _, charset := range charsets {
		lookup(charset, "the Content-Type")
	}
	if len(named) == 0 {
		name(encUTF8, "nothing else")
	}

	var text []byte
	for i, n := range named {
		if use.refusal != nil {
			break
		}
		var decoded []byte
		var valid bool
		if wide && n.e == shown {
			decoded, valid = scan, isUTF16(raw, shown == encUTF16BE)
		} else {
			decoded, valid = n.e.decode(raw)
		}
		switch {
		case !valid:
			refuse(fmt.Errorf("xmlda: the document is not valid %s", n.e.family()))
		case i == 0:
			text = decoded
		case !bytes.Equal(text, decoded):
			refuse(fmt.Errorf("xmlda: the document is not the same text in %s (%s) and in %s (%s)",
				named[0].e, named[0].by, n.e, n.by))
		}
	}
	switch {
	case use.refusal != nil:
		text = scan[length:]
	default:
		// The declaration is ASCII, so it has the same length in every
		// encoding that gave this text.
		text = text[length:]
		first := named[0].e
		if byTransportOnly && len(named) == 1 && (first == encLatin1 || first == encWindows1252) &&
			bytes.ContainsFunc(scan, func(r rune) bool { return r >= utf8.RuneSelf }) {
			use.name = first.String()
			use.doubtful = utf8.Valid(scan) ||
				bytes.ContainsFunc(text, func(r rune) bool { return 0x80 <= r && r <= 0x9F })
		}
	}
	if maxSize > 0 && int64(len(text)) > maxSize {
		return nil, use, &DocumentTooLargeError{Size: int64(len(text)), Limit: maxSize}
	}
	return text, use, nil
}

// encoding is one of the encodings the server reads.
type encoding int

const (
	encUTF8 encoding = iota + 1
	encUSASCII
	encLatin1
	encWindows1252
	encUTF16 // in the byte order the first bytes show
	encUTF16BE
	encUTF16LE
)

// encodingNames holds, in lower case, the names the encodings are accepted
// under, in the XML declaration and in the Content-Type alike: those IANA
// registers for them, "utf8", "ascii" and "cp1252". Any other name is refused.
var encodingNames = map[string]encoding{
	"utf-8": encUTF8, "utf8": encUTF8, "csutf8": encUTF8,
	"us-ascii": encUSASCII, "ascii": encUSASCII, "ansi_x3.4-1968": encUSASCII, "ansi_x3.4-1986": encUSASCII,
	"iso_646.irv:1991": encUSASCII, "iso646-us": encUSASCII, "iso-ir-6": encUSASCII, "us": encUSASCII,
	"ibm367": encUSASCII, "cp367": encUSASCII, "csascii": encUSASCII,
	"iso-8859-1": encLatin1, "iso_8859-1": encLatin1, "iso_8859-1:1987": encLatin1, "latin1": encLatin1,
	"l1": encLatin1, "iso-ir-100": encLatin1, "ibm819": encLatin1, "cp819": encLatin1, "csisolatin1": encLatin1,
	"windows-1252": encWindows1252, "cp1252": encWindows1252, "cswindows1252": encWindows1252,
	"utf-16": encUTF16, "csutf16": encUTF16,
	"utf-16be": encUTF16BE, "csutf16be": encUTF16BE,
	"utf-16le": encUTF16LE, "csutf16le": encUTF16LE,
}

// namedEncoding is an encoding and what named it first, for the text of a
// refusal.
type namedEncoding struct {
	e  encoding
	by string
}

func (e encoding) String() string {
	return [...]string{"", "UTF-8", "US-ASCII", "ISO-8859-1", "Windows-1252", "UTF-16", "UTF-16BE", "UTF-16LE"}[e]
}

func (e encoding) isUTF16() bool { return e >= encUTF16 }

// family is e without its byte order.
func (e encoding) family() encoding {
	if e.isUTF16() {
		return encUTF16
	}
	return e
}

// decode returns raw as UTF-8; valid is false if raw has bytes that are not
// legal in e. A byte-order mark is left out where it is that of e, and is
// text otherwise. The text can be raw itself. e has a byte order if it is
// UTF-16.
func (e encoding) decode(raw []byte) (text []byte, valid bool) {
	switch e {
	case encUTF8:
		raw = bytes.TrimPrefix(raw, utf8BOM)
		return raw, utf8.Valid(raw)
	case encUSASCII:
		return raw, bytes.IndexFunc(raw, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
	case encLatin1:
		return decodeSingleByte(raw, nil), true
	case encWindows1252:
		return decodeSingleByte(raw, &windows1252), true
	}
	bigEndian := e == encUTF16BE
	return decodeUTF16(raw, bigEndian), isUTF16(raw, bigEndian)
}

// charsetUse is what normalizeDocument made of the names of the encoding.
type charsetUse struct {
	// name is the encoding the document was read in because of the
	// transport's charset alone; "" if something else named one, or if the
	// document is ASCII and it made no difference.
	name string
	// doubtful reports that the encoding is probably another one: the
	// document is valid UTF-8, which text in a single-byte encoding hardly
	// ever is by accident, or it has control characters now (U+0080 to
	// U+009F), which no text contains.
	doubtful bool
	// refusal says why the document is not to be processed; nil if it is.
	refusal error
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

// maxDeclarationLen bounds the XML declaration. The grammar allows any
// amount of white space in it; none that is sent has a hundred bytes.
const maxDeclarationLen = 1024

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
	head := raw[:min(len(raw), maxDeclarationLen)]
	rest, ok := bytes.CutPrefix(head, []byte("<?xml"))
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
		if len(raw) > len(head) && !bytes.Contains(head, []byte("?>")) {
			return 0, "", fmt.Errorf("xmlda: XML declaration: longer than %d bytes", maxDeclarationLen)
		}
		return 0, "", d.err
	}
	return len(head) - len(after), label, nil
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
// document, which the XML parser then reports in its own terms. A surrogate
// that is not one of a pair becomes U+FFFD; isUTF16 tells that there is one.
func decodeUTF16(raw []byte, bigEndian bool) []byte {
	if len(raw) >= 2 && ((raw[0] == 0xFF && raw[1] == 0xFE) || (raw[0] == 0xFE && raw[1] == 0xFF)) {
		raw = raw[2:]
	}
	var order binary.ByteOrder = binary.LittleEndian
	if bigEndian {
		order = binary.BigEndian
	}
	// Twice over the text: the size first, so that it is allocated once.
	runes := func(yield func(rune)) {
		for i := 0; i+1 < len(raw); i += 2 {
			r := rune(order.Uint16(raw[i:]))
			if utf16.IsSurrogate(r) {
				pair := utf8.RuneError
				if i+3 < len(raw) {
					pair = utf16.DecodeRune(r, rune(order.Uint16(raw[i+2:])))
				}
				if pair != utf8.RuneError { // no pair stands for U+FFFD
					i += 2
				}
				r = pair
			}
			yield(r)
		}
	}
	size := 0
	runes(func(r rune) { size += utf8.RuneLen(r) })
	out := make([]byte, 0, size)
	runes(func(r rune) { out = utf8.AppendRune(out, r) })
	return out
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
// the bytes 0x80 to 0x9F. A raw of ASCII alone is returned as it is.
func decodeSingleByte(raw []byte, c1 *[32]rune) []byte {
	char := func(b byte) rune {
		if c1 != nil && 0x80 <= b && b <= 0x9F {
			return c1[b-0x80]
		}
		return rune(b)
	}
	size := 0
	for _, b := range raw {
		size += utf8.RuneLen(char(b))
	}
	if size == len(raw) {
		return raw
	}
	out := make([]byte, 0, size)
	for _, b := range raw {
		out = utf8.AppendRune(out, char(b))
	}
	return out
}
