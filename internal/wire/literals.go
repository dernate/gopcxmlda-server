package wire

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// The types it does understand are in understoodTypes. A value of one goes to
// the backend as a Go value, so what is no literal of the type has to be found
// here: Go's parsers take 0x1p-2 for 0.25, 1_0 for 10 and T for true.

// understoodTypes are the types that parseScalar parses, each with the check
// for its literals, in which there is no more whitespace around them. What is a
// literal but beyond the range of the Go type, such as 300 as a byte or a year
// after 9999, is for the parser to refuse. Every text is a string.
var understoodTypes = map[xmlda.ScalarType]func(literal string) bool{
	xmlda.TypeString:  nil,
	xmlda.TypeBoolean: lexical.IsBoolean,
	xmlda.TypeFloat:   lexical.IsFloat, xmlda.TypeDouble: lexical.IsFloat,
	xmlda.TypeDecimal: lexical.IsDecimal,
	xmlda.TypeLong:    lexical.IsInteger, xmlda.TypeInt: lexical.IsInteger, xmlda.TypeShort: lexical.IsInteger, xmlda.TypeByte: lexical.IsInteger,
	xmlda.TypeUnsignedLong: lexical.IsInteger, xmlda.TypeUnsignedInt: lexical.IsInteger, xmlda.TypeUnsignedShort: lexical.IsInteger, xmlda.TypeUnsignedByte: lexical.IsInteger,
	xmlda.TypeBase64Binary: lexical.IsBase64Binary,
	xmlda.TypeDateTime:     lexical.Calendar(lexical.DateTimeForm), xmlda.TypeTime: lexical.Calendar(lexical.TimeForm), xmlda.TypeDate: lexical.Calendar(lexical.DateForm),
	xmlda.TypeDuration: xmlda.ValidDuration,
	xmlda.TypeQName:    lexical.IsQName,
}

// toleratedLiterals are NOT literals of XML Schema, but accepted from a client in
// any letter case, each for the literal it stands for. The keys are in lower
// case. This is a deliberate deviation, decided by the owner of this library on
// 2026-12-28, because known client libraries write them with their language's
// own means:
//
//   - pyopcxmlda 0.1.3, client.py:862, puts Python's str(value) into <Value>:
//     True, False, nan, inf, -inf
//   - zeep 4.3.1, zeep/xsd/types/builtins.py:118 (double, str(value)) and :105
//     (float, the same in upper case): nan, inf, -inf, NAN
//   - opc-xml-da-client (Haskell) before olafklinke's, which continues that
//     of mlabs-haskell: up to 2f92644,
//     library/OpcXmlDaClient/Protocol/XmlConstruction.hs:421-425, it uses
//     show: Infinity, -Infinity. olafklinke's writes INF and -INF, but
//     installations of the older one may still be around; the
//     interoperability test writes its spelling for it.
//
// Each has only one possible meaning, so no value is guessed. Nothing else is
// accepted: not T or 0x1p-2, which Go's parsers would take. What the server
// sends are always the literals of XML Schema.
var toleratedLiterals = map[xmlda.ScalarType]map[string]string{
	xmlda.TypeBoolean: {"true": "true", "false": "false"},
	xmlda.TypeFloat:   toleratedFloats,
	xmlda.TypeDouble:  toleratedFloats,
}

var toleratedFloats = map[string]string{
	"nan": "NaN",
	"inf": "INF", "+inf": "INF", "-inf": "-INF",
	"infinity": "INF", "+infinity": "INF", "-infinity": "-INF",
}

// tolerated returns the literal that text stands for, if it is one of
// toleratedLiterals.
func tolerated(st xmlda.ScalarType, text string) (literal string, ok bool) {
	const longest = len("-infinity")
	if len(text) > longest {
		return "", false
	}
	var lower [longest]byte
	for i := range len(text) {
		c := text[i]
		if 'A' <= c && c <= 'Z' { // only these: strings.ToLower makes an i of the Turkish İ
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	literal, ok = toleratedLiterals[st][string(lower[:len(text)])]
	return literal, ok
}

// inboundLiteral returns the literal of type st that text is, or stands for
// (toleratedLiterals), which a client sent, without the whitespace around it,
// except for a string. The error quotes the
// beginning of the text: it is for the client, see ClientErrorText.
func inboundLiteral(st xmlda.ScalarType, text string) (string, error) {
	isLiteral, ok := understoodTypes[st]
	if !ok {
		return "", fmt.Errorf("xmlda: unsupported scalar type %q", st)
	}
	if isLiteral == nil {
		return text, nil
	}
	text = lexical.Collapse(text)
	if literal, ok := tolerated(st, text); ok {
		return literal, nil
	}
	if !isLiteral(text) {
		reason := "not in the format XML Schema defines"
		switch st {
		case xmlda.TypeBoolean:
			reason = "not a boolean"
		case xmlda.TypeFloat, xmlda.TypeDouble, xmlda.TypeDecimal:
			reason = "not a number"
		case xmlda.TypeLong, xmlda.TypeInt, xmlda.TypeShort, xmlda.TypeByte, xmlda.TypeUnsignedLong, xmlda.TypeUnsignedInt, xmlda.TypeUnsignedShort, xmlda.TypeUnsignedByte:
			reason = "not an integer"
		case xmlda.TypeDateTime, xmlda.TypeDate, xmlda.TypeTime:
			reason += ", or there is no such date or time"
		}
		return "", fmt.Errorf("xmlda: invalid xsd:%s literal %q: %s", st, lexical.Shortened(text), reason)
	}
	return text, nil
}

func init() { valuecheck.RawText = markedUpText }

// markedUpText is valuecheck.RawText. No simple type allows an element in its
// content (XML Schema Part 1, §3.3.4, cvc-type 3.1.2).
func markedUpText(raw []byte) (text string, ok bool) {
	var sb strings.Builder
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.RawToken()
		if err != nil {
			return sb.String(), errors.Is(err, io.EOF)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return "", false
		case xml.CharData:
			sb.Write(t)
		}
	}
}
