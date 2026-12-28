package wire

import (
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// restrictionOf has, for each type of XML Schema that is derived by restriction
// from one an array can have elements of, the type it is directly derived from
// (XML Schema Part 2, §3.3). ID, IDREF and ENTITY are not here for the reason
// given at otherBuiltInTypes in package xmlda.
var restrictionOf = map[string]string{
	"integer": "decimal", "nonPositiveInteger": "integer", "negativeInteger": "nonPositiveInteger",
	"nonNegativeInteger": "integer", "positiveInteger": "nonNegativeInteger",
	"long": "integer", "int": "long", "short": "int", "byte": "short",
	"unsignedLong": "nonNegativeInteger", "unsignedInt": "unsignedLong", "unsignedShort": "unsignedInt", "unsignedByte": "unsignedShort",

	"normalizedString": "string", "token": "normalizedString", "language": "token", "NMTOKEN": "token", "Name": "token", "NCName": "Name",
}

// derivedLiterals are the checks for those of restrictionOf that parseScalar
// does not know.
var derivedLiterals = map[string]func(literal string) bool{
	"integer": lexical.IsInteger, "nonPositiveInteger": lexical.IsNonPositiveInteger, "negativeInteger": lexical.IsNegativeInteger,
	"nonNegativeInteger": lexical.IsNonNegativeInteger, "positiveInteger": lexical.IsPositiveInteger,
	"normalizedString": lexical.IsAnyText, "token": lexical.IsAnyText, "language": lexical.IsLanguage,
	"NMTOKEN": lexical.IsNMTOKEN, "Name": lexical.IsName, "NCName": lexical.IsNCNameLiteral,
}

var spaceToBlank = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ")

// elementType returns the type of an element of a typed array, which the
// element's name says: want. An xsi:type is redundant, or it is that of a type
// derived from it, whose values are values of want as well (XML Schema Part 1,
// §3.3.4, cvc-elt 4.3). With any other it is not known as what the client meant
// the value.
func elementType(d *xml.Decoder, attrs []xml.Attr, want string) (string, error) {
	raw, ok := attrValue(attrs, xml.Name{Space: XSINamespace, Local: "type"})
	if !ok {
		return want, nil
	}
	qn, err := resolveQNameIn(d, attrs, raw)
	if err != nil {
		return "", err
	}
	if qn.Space == xmlda.XSDNamespace {
		for t := qn.Local; t != ""; t = restrictionOf[t] {
			if t == want {
				return qn.Local, nil
			}
		}
	}
	return "", fmt.Errorf("it has the type %s", qn)
}

// typedText returns what to parse as a value of type want for text, the
// content of an element that elementType says is of type typ.
func typedText(typ, want, text string) (string, error) {
	if typ == want {
		return text, nil
	}
	isLiteral, ok := derivedLiterals[typ]
	if !ok {
		_, err := parseScalar(xmlda.ScalarType(typ), text)
		return text, err
	}
	if !isLiteral(lexical.Collapse(text)) {
		return "", fmt.Errorf("xmlda: invalid xsd:%s literal %q", typ, lexical.Shortened(text))
	}
	if want == string(xmlda.TypeString) { // the whitespace is only part of a string proper (Part 2, §4.3.6)
		text = spaceToBlank.Replace(text)
		if typ != "normalizedString" {
			text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == ' ' }), " ")
		}
	}
	return text, nil
}
