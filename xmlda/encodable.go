package xmlda

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// otherBuiltInTypes are the types that every schema has without defining them,
// except those that scalarTypesByQName has: the built-in datatypes of XML
// Schema Part 2: Datatypes (version 1.0), section 3, which are first the
// primitive and then the derived ones here, and the two they all come from. The
// protocol does not ask for them, but "Servers may support values of a type
// other than those specified above" (§2.7.1, p.24): they are passed through as
// they are, like those of a vendor (KindUnknown, ADR-021), if they are literals
// of their type, which the function reports. An anyType has no literals: it can
// have any content.
//
// ENTITY, ENTITIES and NOTATION are not among them, as no message can have a
// valid value of one: an entity has to be declared in a document type
// declaration, which SOAP does not allow, and NOTATION can only be used through
// a type derived from it (XML Schema Part 2, §3.2.19).
//
// Nor are ID, IDREF and IDREFS. Whether a value of one is valid depends on the
// rest of the document: an ID must be the only one of its name, and an IDREF
// must refer to one (XML Schema Part 1, §3.3.4, cvc-id). The value of one item
// cannot know what else is in a response.
var otherBuiltInTypes = map[string]func(literal string) bool{
	"anyType": nil, "anySimpleType": lexical.IsAnyText,

	"gYearMonth": lexical.Calendar("Y-M"), "gYear": lexical.Calendar("Y"), "gMonthDay": lexical.Calendar("--M-D"), "gDay": lexical.Calendar("---D"), "gMonth": lexical.Calendar("--M"),
	"hexBinary": lexical.IsHexBinary, "anyURI": lexical.IsAnyURI,

	"normalizedString": lexical.IsAnyText, "token": lexical.IsAnyText, "language": lexical.IsLanguage,
	"NMTOKEN": lexical.IsNMTOKEN, "NMTOKENS": lexical.IsNMTOKENS, "Name": lexical.IsName, "NCName": lexical.IsNCNameLiteral,
	"integer": lexical.IsInteger, "nonPositiveInteger": lexical.IsNonPositiveInteger, "negativeInteger": lexical.IsNegativeInteger,
	"nonNegativeInteger": lexical.IsNonNegativeInteger, "positiveInteger": lexical.IsPositiveInteger,
}

// CheckEncodable reports whether v can be put on the wire, and if not,
// why. A Value that passes is guaranteed to marshal. Of a type of OPC XML-DA,
// or one built into XML Schema other than anyType, its content is also valid
// for the type it declares.
//
// The content of a vendor's type and of an xsd:anyType is not checked for
// validity against any schema, here or elsewhere. That includes an element
// inside it that states a type with xsi:type, or that is one of the protocol's:
// its content is not checked against that type, so a reply with such a value
// can be invalid. What is assured is that the content can be written again as
// well-formed XML. That is checked where such a value is read, which is the
// only way to make one, not by this function (ADR-021).
//
// Most constructors cannot go wrong, but some take what only the caller
// can get right: NewString (see ValidText), NewDecimalValue (Decimal is a
// string type anyone can convert to), NewQNameValue, NewQualityValue, NewNil,
// and the date types for years XML Schema does not have. A response is one
// document, so a value like that has to be found before encoding starts:
// afterwards it costs all the other items their response too. The server
// package makes this check for every value a backend returns.
//
// The error names the declared type and the reason but not the value,
// which is process data and must not end up in a log.
func (v Value) CheckEncodable() error {
	if !v.IsValid() {
		return errors.New("xmlda: the value was never constructed and has no type")
	}
	if !lexical.IsNCName(v.typeName.Local) || !v.possibleNamespace(v.typeName.Space) {
		return fmt.Errorf("xmlda: %s is not a possible name of a type", v.typeName)
	}
	if v.kind == KindUnknown {
		// A type of a vendor has a namespace of the vendor. With a name that
		// these two do not define, no document is valid.
		switch v.typeName.Space {
		case Namespace:
			return fmt.Errorf("xmlda: OPC XML-DA has no type %s for values", lexical.Shortened(v.typeName.Local))
		case XSDNamespace:
			isLiteral, ok := otherBuiltInTypes[v.typeName.Local]
			if !ok {
				return fmt.Errorf("xmlda: XML Schema has no type %s for values", lexical.Shortened(v.typeName.Local))
			}
			if isLiteral != nil && !v.isNil {
				if text, ok := simpleContent(v.raw.InnerXML); !ok || !isLiteral(text) {
					return fmt.Errorf("xmlda: the value is not a possible %s", v.typeName)
				}
			}
		default:
			if !v.longNamespaceOK && !lexical.IsNamespaceURI(v.typeName.Space) {
				return fmt.Errorf("xmlda: %s is not a possible name of a type: %s", v.typeName, lexical.NoNamespaceURI)
			}
		}
	}
	if v.isNil {
		return nil
	}
	reason := ""
	switch v.kind {
	case KindScalar:
		if qn, ok := v.scalar.(QName); ok {
			valuecheck.CountBytes(len(qn.Local))
			switch {
			case !lexical.IsNCName(qn.Local) || !v.possibleNamespace(qn.Space):
				reason = "it is not a qualified name"
			case !v.longNamespaceOK && !lexical.IsNamespaceURI(qn.Space):
				reason = lexical.NoNamespaceURI
			}
			break
		}
		reason = unencodableScalar(v.scalar, v.typ)
	case KindQuality:
		if q, ok := v.scalar.(OPCQuality); ok {
			if err := q.CheckEncodable(); err != nil {
				reason = strings.TrimPrefix(err.Error(), "xmlda: ")
			}
		}
	case KindArray:
		switch data := v.array.data.(type) {
		case []Value:
			for i, elem := range data {
				if err := elem.CheckEncodable(); err != nil {
					return fmt.Errorf("xmlda: %s element %d: %w", v.typeName, i, err)
				}
			}
		case []string:
			for i, elem := range data {
				if reason = unencodableScalar(elem, TypeString); reason != "" {
					return fmt.Errorf("xmlda: %s element %d: %s", v.typeName, i, reason)
				}
			}
		case []*string:
			for i, elem := range data {
				if elem == nil {
					continue
				}
				if reason = unencodableScalar(*elem, TypeString); reason != "" {
					return fmt.Errorf("xmlda: %s element %d: %s", v.typeName, i, reason)
				}
			}
		case []Decimal:
			for i, elem := range data {
				if reason = unencodableScalar(elem, TypeDecimal); reason != "" {
					return fmt.Errorf("xmlda: %s element %d: %s", v.typeName, i, reason)
				}
			}
		case []time.Time:
			for i, elem := range data {
				if reason = unencodableScalar(elem, TypeDateTime); reason != "" {
					return fmt.Errorf("xmlda: %s element %d: %s", v.typeName, i, reason)
				}
			}
		}
	}
	if reason != "" {
		return fmt.Errorf("xmlda: the value is not a possible %s: %s", v.typeName, reason)
	}
	return nil
}

// simpleContent returns the text of raw, the content of a value of a simple
// type; ok is false if there is an element in it.
func simpleContent(raw []byte) (text string, ok bool) {
	valuecheck.CountBytes(len(raw))
	if !lexical.HasMarkup(raw) {
		// Without markup it is the text itself, if it is one at all.
		text = string(raw)
		return text, ValidText(text)
	}
	return valuecheck.RawText(raw)
}

// possibleNamespace reports whether uri, of v's type or its content, can be
// the name of a namespace.
func (v Value) possibleNamespace(uri string) bool {
	if uri == lexical.XMLNSNamespace {
		return false
	}
	if v.longNamespaceOK {
		return true
	}
	valuecheck.CountSteps(len(uri))
	return ValidText(uri)
}

// ValidText reports whether an XML document can contain s: whether it is
// valid UTF-8 and has only characters of XML 1.0 (§2.2), which leaves out
// most control characters. The encoder would write U+FFFD in place of
// anything else, so that a client gets another string than the one meant.
// Text from devices often is in another encoding, such as ISO-8859-1, and has
// to be converted, or is no text but bytes, for which there is NewBytes.
func ValidText(s string) bool { return lexical.ValidText(s) }

// unencodableScalar returns why val has no literal in type t, "" if it has
// one. Types not listed have one for every value their Go type can hold.
func unencodableScalar(val any, t ScalarType) string {
	switch val := val.(type) {
	case Decimal:
		valuecheck.CountBytes(len(val))
		if !lexical.IsDecimal(string(val)) {
			return "it is not a decimal literal"
		}
	case string:
		if t == TypeDuration {
			if !ValidDuration(val) {
				return "it is not a duration literal"
			}
			break
		}
		valuecheck.CountBytes(len(val))
		if !ValidText(val) {
			return "it contains bytes that are not UTF-8, or characters that XML does not have"
		}
	case time.Time:
		// XSD Part 2 §3.2.7: "0000" is not a year. Later years may have
		// more than four digits. A time carries no year at all.
		if t == TypeDateTime && val.UTC().Year() < 1 || t == TypeDate && val.Year() < 1 {
			return "it lies before the year 1"
		}
		if t == TypeDate && !lexical.HasTimezone(val) {
			return "its timezone offset is not a whole number of minutes up to 14 hours"
		}
	}
	return ""
}
