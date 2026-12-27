package xmlda

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// CheckEncodable reports whether v can be put on the wire, and if not,
// why. A Value that passes is guaranteed to marshal, into content that is
// valid for the type it declares.
//
// Most constructors cannot go wrong, but some take what only the caller
// can get right: NewString (see ValidText), NewDuration, NewDecimalValue (Decimal is a string type
// anyone can convert to), NewQNameValue, NewQualityValue, NewNil, and the
// date types for years XML Schema does not have. A response is one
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
	if !isNCName(v.typeName.Local) || v.typeName.Space == xmlnsNamespace || !ValidText(v.typeName.Space) {
		return fmt.Errorf("xmlda: %s is not a possible name of a type", v.typeName)
	}
	if v.isNil {
		return nil
	}
	reason := ""
	switch v.kind {
	case KindScalar:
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

// ValidText reports whether an XML document can contain s: whether it is
// valid UTF-8 and has only characters of XML 1.0 (§2.2), which leaves out
// most control characters. The encoder would write U+FFFD in place of
// anything else, so that a client gets another string than the one meant.
// Text from devices often is in another encoding, such as ISO-8859-1, and has
// to be converted, or is no text but bytes, for which there is NewBytes.
func ValidText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
			return false
		}
	}
	return true
}

// unencodableScalar returns why val has no literal in type t, "" if it has
// one. Types not listed have one for every value their Go type can hold.
func unencodableScalar(val any, t ScalarType) string {
	switch val := val.(type) {
	case Decimal:
		if !decimalPattern.MatchString(string(val)) {
			return "it is not a decimal literal"
		}
	case string:
		if !ValidText(val) {
			return "it contains bytes that are not UTF-8, or characters that XML does not have"
		}
		if t == TypeDuration && !ValidDuration(val) {
			return "it is not a duration literal"
		}
	case QName:
		if !isNCName(val.Local) || val.Space == xmlnsNamespace || !ValidText(val.Space) {
			return "it is not a qualified name"
		}
	case time.Time:
		// XSD Part 2 §3.2.7: "0000" is not a year. Later years may have
		// more than four digits. A time carries no year at all.
		if t == TypeDateTime && val.UTC().Year() < 1 || t == TypeDate && val.Year() < 1 {
			return "it lies before the year 1"
		}
		if t == TypeDate && !hasXSDTimezone(val) {
			return "its timezone offset is not a whole number of minutes up to 14 hours"
		}
	}
	return ""
}
