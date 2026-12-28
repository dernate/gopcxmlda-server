package wire

import (
	"encoding/xml"
	"errors"
	"fmt"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// OPCError is one entry in a response's Errors list: an ErrorCode plus
// its human-readable text (§2.6, §3.1.9).
type OPCError struct {
	ID   xmlda.ErrorCode
	Text string
}

// Errors is a response's deduplicated list of OPCError entries. Its wire
// representation is one <Errors> element per entry (REQ-ERROR-003).
type Errors []OPCError

// DedupeErrors builds a response's Errors list from the ErrorCodes
// attached to that response's items/properties. Codes are deduplicated:
// multiple items sharing one code produce a single Errors entry
// (REQ-ERROR-003). Zero-value codes ("no abnormal condition") are
// skipped. If textOf is nil, StandardErrorText is used; callers with
// vendor codes should supply a textOf that falls back to
// StandardErrorText for standard codes.
func DedupeErrors(codes []xmlda.ErrorCode, textOf func(xmlda.ErrorCode) string) Errors {
	if textOf == nil {
		textOf = xmlda.StandardErrorText
	}
	seen := make(map[xmlda.ErrorCode]bool, len(codes))
	var out Errors
	for _, c := range codes {
		if c.IsZero() || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, OPCError{ID: c, Text: textOf(c)})
	}
	return out
}

// MarshalXML implements xml.Marshaler, rendering <Errors ID="prefix:CODE">
// with a nested <Text> child, per §2.6's example.
func (e OPCError) MarshalXML(enc *xml.Encoder, start xml.StartElement) error {
	start.Attr = mergeAttrs(start.Attr, qnameAttr(enc, start.Attr, "ID", e.ID.QName)...)
	if err := enc.EncodeToken(start); err != nil {
		return err
	}
	if e.Text != "" {
		if err := enc.EncodeElement(e.Text, xml.StartElement{Name: xml.Name{Local: "Text"}}); err != nil {
			return err
		}
	}
	return enc.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler.
func (e *OPCError) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	idRaw, ok := attrValue(start.Attr, xml.Name{Local: "ID"})
	if !ok {
		return fmt.Errorf("xmlda: <Errors> element is missing a required ID attribute")
	}
	var shadow struct {
		Text string `xml:"Text"`
	}
	if err := d.DecodeElement(&shadow, &start); err != nil {
		return fmt.Errorf("xmlda: decoding <Errors ID=%q>: %w", idRaw, err)
	}
	id, err := resolveQNameIn(d, start.Attr, idRaw)
	if err != nil {
		return err
	}
	e.ID = xmlda.ErrorCode{QName: id}
	e.Text = shadow.Text
	return nil
}

// ItemDecodeError reports that one request item could not be interpreted:
// a malformed attribute value (MaxAge, Deadband, RequestedSamplingRate,
// EnableBuffering, Timestamp), an unresolvable ReqType prefix, or a
// <Value> whose content does not match its declared xsi:type.
//
// It is deliberately NOT returned from UnmarshalXML. OPC XML-DA models an
// item-level problem as that item's own ResultID, with the rest of the
// request still processed — the whole Errors list (§2.6, §3.1.9) exists
// for exactly that. Failing the decode instead turns one malformed
// attribute in a 1000-item batch into a whole-operation fault that
// reports nothing about any of the other 999 items, and names the bad
// value without saying which item carried it. So the per-item request
// types carry one of these in a DecodeErr field and the server layer maps
// it to Code.
//
// Structural XML failures (not well-formed, no SOAP Body, an unknown
// operation, a malformed list-level attribute that applies to every item
// at once) remain whole-operation faults: none of them is a condition a
// single item's ResultID could truthfully describe.
type ItemDecodeError struct {
	// Field names the attribute or child element that could not be read,
	// e.g. "MaxAge" or "Value".
	Field string
	// Code is the per-item ResultID this condition maps to.
	Code xmlda.ErrorCode
	// Err is the underlying parse failure.
	Err error
}

// Error implements the error interface.
func (e *ItemDecodeError) Error() string {
	return fmt.Sprintf("xmlda: item %s: %v", e.Field, e.Err)
}

// Unwrap supports errors.Is/errors.As against the underlying failure.
func (e *ItemDecodeError) Unwrap() error { return e.Err }

// ItemResultIDFor maps a request item's DecodeErr to the per-item ResultID
// to report for it. An *ItemDecodeError carrying a code is honored
// precisely; anything else — including a nil error, which callers should
// not pass — falls back to E_FAIL.
func ItemResultIDFor(err error) xmlda.ErrorCode {
	var ide *ItemDecodeError
	if errors.As(err, &ide) && !ide.Code.IsZero() {
		return ide.Code
	}
	return xmlda.ErrFail
}

// ItemDiagnosticFor returns per-item DiagnosticInfo text for a decode
// failure: which field could not be read, and why.
//
// This text describes the client's own malformed input, never a server
// internal (see ClientErrorText), so returning it is safe and is the only way the
// client learns WHICH of its items was rejected — the deduplicated Errors
// entry carries the code but not the item (docs/specification/error-mapping.md).
func ItemDiagnosticFor(err error) string {
	if err == nil {
		return ""
	}
	var ide *ItemDecodeError
	if errors.As(err, &ide) {
		return "could not read " + ide.Field + ": " + ClientErrorText(ide.Err)
	}
	return ClientErrorText(err)
}
