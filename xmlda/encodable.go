package xmlda

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// CheckEncodable reports whether v can be put on the wire, and if not,
// why. A Value that passes is guaranteed to marshal, into content that is
// valid for the type it declares.
//
// Most constructors cannot go wrong, but some take what only the caller
// can get right: NewDuration, NewDecimalValue (Decimal is a string type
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
	if !isNCName(v.typeName.Local) || v.typeName.Space == xmlnsNamespace {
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

// unencodableScalar returns why val has no literal in type t, "" if it has
// one. Types not listed have one for every value their Go type can hold.
func unencodableScalar(val any, t ScalarType) string {
	switch val := val.(type) {
	case Decimal:
		if !decimalPattern.MatchString(string(val)) {
			return "it is not a decimal literal"
		}
	case string:
		if t == TypeDuration && !ValidDuration(val) {
			return "it is not a duration literal"
		}
	case QName:
		if !isNCName(val.Local) || val.Space == xmlnsNamespace {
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
