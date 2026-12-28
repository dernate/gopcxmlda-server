package wire

import (
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// ItemValueList is the shared <RItemList> shape used by Read and Write
// responses: the specification's ReplyItemList.
//
// It is emitted with xsi:type="opc:ReplyItemList" and an empty Reserved
// attribute, matching the real captured traffic in
// testdata/responses/read_182.response.xml. Neither carries information:
// Reserved exists purely to stop certain WSDL code generators from
// flattening the wrapper into a bare array, and the xsi:type is
// redundant with the element name. Both are emitted anyway for the same
// reason ReplyBase, ItemValue and OPCQuality already declare theirs —
// strict and .NET-generated clients may expect the type annotation, and
// applying that convention to three of the four wrapper types while
// silently skipping the fourth is the kind of inconsistency that only
// shows up against a client nobody tested with.
type ItemValueList struct {
	Items []ItemValue
}

// MarshalXML implements xml.Marshaler.
func (l ItemValueList) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	start.Attr = mergeAttrs(start.Attr, typeAttrs(e, start.Attr, xmlda.QName{Space: xmlda.Namespace, Local: "ReplyItemList"})...)
	start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "Reserved"}, Value: ""})
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	for _, it := range l.Items {
		if err := e.EncodeElement(it, xml.StartElement{Name: xml.Name{Local: "Items"}}); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler.
func (l *ItemValueList) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	items, err := decodeRepeatedElements[ItemValue](d, "Items", "RItemList")
	if err != nil {
		return err
	}
	l.Items = items
	return nil
}

// ItemValue is the wire shape for a data-bearing item, used by
// Read/Write/Subscribe/SubscriptionPolledRefresh results (§3.1.5, pp.30-33)
// and, for Write, by the request as well.
type ItemValue struct {
	// ItemName identifies the item.
	ItemName string
	// ItemPath, together with ItemName, identifies the item. nil vs. a
	// pointer to "" is meaningful — see ItemParams's doc comment.
	ItemPath *string
	// ClientItemHandle is the client-assigned handle, echoed back.
	ClientItemHandle string
	// Value is nil if no <Value> element is present at all (e.g. a
	// write-only item on Read, or Bad quality with no last-known value).
	// A present Value that itself reports IsNil() true represents an
	// explicit xsi:nil="true" element (a known type with no value); these
	// are two distinct "no value" representations — see REQ-TYPE-008. The
	// second occurs in requests; the server does not send it (see NewNil).
	Value *xmlda.Value
	// Quality is this item's quality, or nil if it carries none.
	//
	// A pointer, not a value, for two independent reasons.
	//
	// On encode: an item that carries no sample at all (an unknown item
	// name, a write-only item read back) must not assert a quality.
	// <Quality> is minOccurs="0" in the schema, and the zero OPCQuality
	// emits no attributes at all — which, under the schema's OWN
	// attribute defaults, a conforming client reads as
	// QualityField="good". A failing item was therefore reported as
	// good-quality-with-no-value, contradicting its own
	// ResultID="opc:E_UNKNOWNITEMNAME"; for a client that maps this field
	// onto OPC DA's wQuality — the usual shape of a DA/XML-DA bridge —
	// the quality is the half that reaches the process image.
	//
	// On decode: nil distinguishes "no <Quality> element" from "<Quality/>
	// carrying no attributes", which is a legitimate way for a client to
	// write good/none/0 explicitly. A value-typed OPCQuality could not tell those
	// apart, because both are its zero, so an explicit
	// empty <Quality/> in a Write request was silently dropped instead of
	// being applied.
	Quality *xmlda.OPCQuality
	// Timestamp is nil if not present (gated by quality and by
	// RequestOptions.ReturnItemTime — see quality.ResolveValuePresence and
	// docs/architecture/data-flow.md).
	Timestamp *time.Time
	// ResultID is set if this item carries an abnormal condition; the
	// zero ErrorCode means none.
	ResultID xmlda.ErrorCode
	// DiagnosticInfo is verbose, non-deduplicated per-item diagnostic
	// text. A pointer, because §3.1.6 makes the element's PRESENCE the
	// answer to ReturnDiagnosticInfo rather than its content: "The server
	// is required to return specific diagnostic information or a blank
	// string if diagnostic information is not available." nil means the
	// client did not ask (no element); a non-nil pointer to "" means it
	// asked and there was nothing to say, which is the blank string the
	// specification calls for.
	DiagnosticInfo *string
	// DecodeErr is non-nil when this item was structurally readable but
	// one of its own attributes or its <Value> could not be interpreted
	// (see ItemDecodeError). Used on the request side (Write): the server
	// layer turns it into this one item's ResultID rather than failing the
	// whole operation. Always an *ItemDecodeError when non-nil.
	DecodeErr error
}

// QualityOrDefault returns iv's quality, or the specification's wire
// default (good/none/0) when the item carried no <Quality> element —
// which is what a conforming client must assume for an absent one
// (REQ-QUALITY-002). Use this rather than dereferencing Quality, which is
// nil for an item that reports a condition instead of a value.
func (iv ItemValue) QualityOrDefault() xmlda.OPCQuality {
	if iv.Quality == nil {
		return xmlda.OPCQuality{}
	}
	return *iv.Quality
}

// MarshalXML implements xml.Marshaler. It always adds an xsi:type
// attribute declaring this element as ItemValue, matching the real-world
// wire pattern observed in testdata/responses/subscribe_680.response.xml
// (ItemValue, OPCQuality, and ReplyBase are all emitted this way — likely
// because the schema declares them as members of a polymorphic type,
// which strict/.NET-generated clients may expect xsi:type to disambiguate).
//
// A Value of type time, date or duration is transmitted the way §2.7.1 p.24
// words it, see withQualifier.
func (iv ItemValue) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	// Grown once rather than six times. ItemValue is the per-item hot path
	// — a 1000-item Read writes a thousand of these — and encoding/xml
	// hands over a nil or short Attr slice, so each conditional append
	// below reallocated and copied.
	start.Attr = slices.Grow(start.Attr, 8)
	start.Attr = mergeAttrs(start.Attr, typeAttrs(e, start.Attr, xmlda.QName{Space: xmlda.Namespace, Local: "ItemValue"})...)
	if iv.ItemName != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "ItemName"}, Value: iv.ItemName})
	}
	if iv.ItemPath != nil {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "ItemPath"}, Value: *iv.ItemPath})
	}
	if iv.ClientItemHandle != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "ClientItemHandle"}, Value: iv.ClientItemHandle})
	}
	if !iv.ResultID.IsZero() {
		start.Attr = mergeAttrs(start.Attr, qnameAttr(e, start.Attr, "ResultID", iv.ResultID.QName)...)
	}
	if iv.Timestamp != nil {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "Timestamp"}, Value: lexical.FormatDateTime(*iv.Timestamp)})
	}
	var value xml.Marshaler
	if iv.Value != nil {
		var qualifier xmlda.QName
		var err error
		value, qualifier, err = transmitted(*iv.Value)
		if err != nil {
			return err
		}
		if !qualifier.IsZero() {
			start.Attr = mergeAttrs(start.Attr, qnameAttr(e, start.Attr, "ValueTypeQualifier", qualifier)...)
		}
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	// Child order is the schema's own xsd:sequence — DiagnosticInfo,
	// Value, Quality (§3.1.5) — and a sequence is ordered, so a
	// schema-validating or sequence-position-decoding client rejects any
	// other order. The real captured traffic in
	// testdata/responses/subscribe_680.response.xml agrees: Value then
	// Quality.
	if iv.DiagnosticInfo != nil {
		// DiagnosticInfo is an ELEMENT in the schema, not an attribute:
		// <s:element minOccurs="0" maxOccurs="1" name="DiagnosticInfo"
		// type="s:string"/>. It used to be emitted as an attribute, which
		// no schema-bound client would find.
		if err := e.EncodeElement(*iv.DiagnosticInfo, xml.StartElement{Name: xml.Name{Local: "DiagnosticInfo"}}); err != nil {
			return err
		}
	}
	if value != nil {
		if err := e.EncodeElement(value, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
			return err
		}
	}
	// Omitted entirely when nil: see Quality's doc comment on why an item
	// with no sample must not emit one.
	if iv.Quality != nil {
		if err := e.EncodeElement(QualityElement{*iv.Quality}, xml.StartElement{Name: xml.Name{Local: "Quality"}}); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler.
//
// It reads the children with its own token loop rather than through a
// struct-tag shadow, for two reasons that both come back to keeping one
// bad item from destroying a whole request. First, it lets a rejected
// <Value> or attribute be recorded in DecodeErr while decoding continues:
// encoding/xml's own field decoding aborts the enclosing element on the
// first field error, leaving the token stream mid-element so the
// surrounding <Items> loop cannot recover. Second, the loop consumes
// through this element's end tag on every path, which is the invariant
// the surrounding loop depends on (ValueElement and
// QualityElement guarantee the same for themselves).
//
// A time, date or duration is accepted in both forms: as the
// specification has it transmitted, which is a dateTime or string with a
// ValueTypeQualifier attribute (§2.7.1 p.24), and with its own type as the
// xsi:type of <Value>. See docs/specification/open-questions.md OQ-12.
func (iv *ItemValue) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	// --- attributes: all read from start.Attr, so nothing here can leave
	// the decoder in an unexpected position. ---
	iv.ItemName, _ = attrValue(start.Attr, xml.Name{Local: "ItemName"})
	if v, ok := attrValue(start.Attr, xml.Name{Local: "ItemPath"}); ok {
		iv.ItemPath = &v
	}
	iv.ClientItemHandle, _ = attrValue(start.Attr, xml.Name{Local: "ClientItemHandle"})
	// The attribute spelling of DiagnosticInfo is tolerated because this
	// library itself emitted that form until the encoder was corrected to
	// the schema's element, so a peer (or a stored fixture) may still
	// carry it. An element, if present, wins.
	if v, ok := attrValue(start.Attr, xml.Name{Local: "DiagnosticInfo"}); ok {
		iv.DiagnosticInfo = &v
	}

	var decodeErr error
	record := func(field string, code xmlda.ErrorCode, err error) {
		if decodeErr == nil {
			decodeErr = &ItemDecodeError{Field: field, Code: code, Err: err}
		}
	}

	if raw, ok := attrValue(start.Attr, xml.Name{Local: "Timestamp"}); ok && lexical.Collapse(raw) != "" {
		// An empty Timestamp is "no timestamp", for the same reason an
		// empty RequestDeadline is (see wireTime, replybase.go).
		// lexical.ParseDateTime, not a time.Time struct field: xsd:dateTime's
		// timezone offset is optional and time.Time.UnmarshalText's is
		// not, so a conforming Write carrying
		// Timestamp="2026-08-30T12:00:00" used to fault the entire
		// request. See wireTime (replybase.go).
		var t time.Time
		raw, err := inboundLiteral(xmlda.TypeDateTime, raw)
		if err == nil {
			t, err = lexical.ParseDateTime(raw)
		}
		if err != nil {
			record("Timestamp", xmlda.ErrFail, err)
		} else {
			iv.Timestamp = &t
		}
	}
	if raw, ok := presentAttr(start.Attr, "ResultID"); ok {
		rid, err := resolveQNameIn(d, start.Attr, raw)
		if err != nil {
			record("ResultID", xmlda.ErrFail, err)
		} else {
			iv.ResultID = xmlda.ErrorCode{QName: rid}
		}
	}
	// Resolved here, once, because an item may have any number of <Value>
	// children and of attributes to look for the prefix in.
	qualifierRaw, hasQualifier := presentAttr(start.Attr, "ValueTypeQualifier")
	var qualifier xmlda.QName
	var qualifierErr error
	if hasQualifier {
		qualifier, qualifierErr = resolveQNameIn(d, start.Attr, qualifierRaw)
	}

	// --- children ---
	// once refuses a second <Value> or <Quality>: the last one would be
	// written, and nothing would say so.
	once := func(seen *bool, name string) {
		if *seen {
			record(name, xmlda.ErrBadType, fmt.Errorf("more than one <%s>", name))
		}
		*seen = true
	}
	var valueSeen, qualitySeen bool
	var value ValueElement
	for done := false; !done; {
		tok, err := d.Token()
		if err != nil {
			return fmt.Errorf("xmlda: decoding ItemValue: %w", err)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			done = true
		case xml.StartElement:
			switch {
			case isElement(t.Name, "DiagnosticInfo"):
				text, err := elementText(d, t)
				if err != nil {
					return err
				}
				// The element wins over the tolerated attribute spelling,
				// including when it is empty: an empty element is the
				// specification's own "blank string" answer, not an absence.
				iv.DiagnosticInfo = &text
			case isElement(t.Name, "Value"):
				once(&valueSeen, "Value")
				vt := t
				if hasQualifier && qualifierErr == nil {
					vt.Attr = valueTypeFromQualifier(qualifier, qualifierRaw, vt.Attr)
				}
				var v ValueElement
				if err := v.UnmarshalXML(d, vt); err != nil {
					// E_BADTYPE: a <Value> whose content does not match
					// its declared xsi:type, or that declares none at
					// all, is exactly the specification's bad-type
					// condition for that one item. A number too large
					// or too small for its declared type is of the
					// right kind, and E_RANGE says so: "The value was
					// out of range" (§3.1.9 p.38, listed for Write on
					// p.55).
					record("Value", literalErrorCode(err), err)
					continue
				}
				value = v
				iv.Value = &value.Value
			case isElement(t.Name, "Quality"):
				once(&qualitySeen, "Quality")
				var q QualityElement
				if err := q.UnmarshalXML(d, t); err != nil {
					// The same distinction as for a value: "BAD" is no
					// literal of its type, and 300 is out of range for
					// VendorField. E_FAIL is not among the codes for an
					// item of a Write (p.55), and E_NOTSUPPORTED would say
					// that a quality cannot be written at all.
					record("Quality", literalErrorCode(err), err)
					continue
				}
				iv.Quality = &q.Quality
			default:
				if err := d.Skip(); err != nil {
					return err
				}
			}
		}
	}

	if hasQualifier && iv.Value != nil {
		err := qualifierErr
		switch {
		case iv.Value.Kind() != xmlda.KindScalar || iv.Value.Type() != xmlda.TypeDateTime && iv.Value.Type() != xmlda.TypeString:
			// "For all values of types other than time, date and duration,
			// this attribute will be missing or if not missing, then
			// ignored" (§3.1.5 p.31), so it may as well be unreadable.
			err = nil
		case err == nil:
			err = applyValueTypeQualifier(&value, qualifier) // iv.Value is in it
		}
		if err != nil {
			record("ValueTypeQualifier", xmlda.ErrBadType, err)
		}
	}
	iv.DecodeErr = decodeErr
	return nil
}

// literalErrorCode returns the result code for a literal that could not be
// parsed as what it is declared to be.
func literalErrorCode(err error) xmlda.ErrorCode {
	if errors.Is(err, strconv.ErrRange) {
		return xmlda.ErrRange
	}
	return xmlda.ErrBadType
}

// timeOfDayDate is the date in the xsd:dateTime that a time is transmitted
// as. The specification does not name one. §2.7.1 (p.24) maps time to
// VT_DATE, which counts days from this date, so it is the one a time of day
// without a date has there, and in .NET what DateTime.FromOADate returns for
// it. The other obvious candidate is the first day of year 1, the date of
// .NET's DateTime.MinValue. A client that converts such a dateTime to a
// timezone west of the one it was sent in would leave the range of DateTime.
const timeOfDayDate = "1899-12-30"

// transmitted returns v in the form in which an ItemValue transmits it and
// the ValueTypeQualifier that belongs to it, which is the zero QName for
// most types. "time, and date are transmitted as dateTime while duration is
// transmitted as a string. A ValueTypeQualifier attribute is included when
// values of this type are transmitted" (§2.7.1 p.24).
//
// Only ItemValue has that attribute (§3.1.5 p.30, Appendix B). The value of
// an ItemProperty and an element of an ArrayOfAnyType have nothing that could
// say that a dateTime is a time, and keep the type's own name as xsi:type.
//
// The timezone, or the lack of one (NoTimezone), is the same in both forms.
func transmitted(v xmlda.Value) (xml.Marshaler, xmlda.QName, error) {
	if v.Kind() != xmlda.KindScalar || v.Type() != xmlda.TypeTime && v.Type() != xmlda.TypeDate && v.Type() != xmlda.TypeDuration {
		return ValueElement{Value: v}, xmlda.QName{}, nil
	}
	as := xmlda.TypeDateTime
	if v.Type() == xmlda.TypeDuration {
		as = xmlda.TypeString
	}
	typeName := xmlda.QName{Space: xmlda.XSDNamespace, Local: string(as)}
	if v.IsNil() {
		return ValueElement{Value: xmlda.NewNil(typeName)}, v.TypeName(), nil
	}
	checked := v // so that not every value of a reply is copied to the heap, but these
	if err := valuecheck.Check(&checked); err != nil {
		return nil, xmlda.QName{}, err
	}
	var text string
	if v.Type() == xmlda.TypeDuration {
		var err error
		if text, err = v.Duration(); err != nil {
			return nil, xmlda.QName{}, err
		}
	} else {
		t, err := v.Time()
		if err != nil {
			return nil, xmlda.QName{}, err
		}
		if v.Type() == xmlda.TypeTime {
			text = timeOfDayDate + "T" + lexical.FormatTime(t)
		} else {
			text = t.Format("2006-01-02") + "T00:00:00" + lexical.FormatTimezone(t)
		}
	}
	// As text, because a dateTime would be written in UTC.
	return textElement{typeName: typeName, text: text}, v.TypeName(), nil
}

// textElement is a <Value> of a simple type. Nothing checks its text: only
// transmitted makes one, of a value that it has just checked.
type textElement struct {
	typeName xmlda.QName
	text     string
}

// MarshalXML implements xml.Marshaler.
func (t textElement) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	start.Attr = mergeAttrs(start.Attr, typeAttrs(e, start.Attr, t.typeName)...)
	return writeText(e, start, t.text)
}

// valueTypeFromQualifier supplies a missing xsi:type on a <Value> from the
// enclosing ItemValue's ValueTypeQualifier, returning attrs unchanged when
// it has nothing to add.
//
// This is a deliberate tolerance, not a reading of the specification.
// §2.7.1 presents ValueTypeQualifier as an accompaniment to an
// already-typed value (a dateTime carrying "this is really an xsd:time"),
// and §3.4 makes Value required on a Write, so an item whose <Value>
// declares no type at all is that item's E_BADTYPE by the letter of the
// spec — which is what this package did, and still does whenever the
// qualifier cannot stand in.
//
// What justifies bending: it only ever turns a rejected item into an
// accepted one, and it cannot change how a conforming request decodes.
// A <Value> that carries its own xsi:type keeps it, and
// applyValueTypeQualifier's narrowing pass still runs afterwards, so
// dateTime+ValueTypeQualifier="xsd:time" is unaffected. Against that, it
// is what makes a real published client interoperate at all:
// NothinRandom/pyopcxmlda writes the attribute as xsi:Type, which in a
// case-sensitive language is a different and meaningless attribute,
// leaving ValueTypeQualifier as the only type the request states.
//
// It is restricted to qualifiers naming an XSD scalar type this package
// can decode. A vendor QName, or one naming an array type, stays the
// decode error it was rather than becoming a silently untyped value.
func valueTypeFromQualifier(qn xmlda.QName, qualifierRaw string, attrs []xml.Attr) []xml.Attr {
	if _, typed := attrValue(attrs, xml.Name{Space: XSINamespace, Local: "type"}); typed {
		return attrs
	}
	if xmlda.NewNil(qn).Kind() != xmlda.KindScalar {
		return attrs
	}
	return append(slices.Clone(attrs), xml.Attr{
		Name:  xml.Name{Space: XSINamespace, Local: "type"},
		Value: qualifierRaw,
	})
}

// applyValueTypeQualifier reinterprets v's semantic scalar type per a
// ValueTypeQualifier attribute, resolved to qn (OQ-12): a dateTime-typed v becomes
// time or date, and a string-typed v becomes duration, according to the
// qualifier's local name. Any other qualifier, or a v whose current type
// doesn't match the expected wire-base type for that qualifier, is left
// unchanged.
//
// The reinterpretation is tolerant about WHICH qualifiers it honors and
// strict about the literal it retypes. Retyping without re-parsing was
// the tolerant reading, and it moved the failure from the decoder to the
// encoder: a <Value xsi:type="xsd:string">hello</Value> carrying
// ValueTypeQualifier="xsd:duration" decoded cleanly, was written to the
// backend, and only then failed to encode — collapsing the whole
// response into an opaque E_FAIL after the write had already happened,
// so the client could not even tell whether it had. A literal that does
// not fit the type it is being retyped to is that one item's E_BADTYPE,
// which is what the caller makes of the error returned here.
func applyValueTypeQualifier(v *ValueElement, qn xmlda.QName) error {
	if qn.Space != xmlda.XSDNamespace {
		return nil
	}
	switch qn.Local {
	case "time", "date":
		switch {
		case v.Value.Type() != xmlda.TypeDateTime:
		case v.Value.IsNil():
			v.Value = xmlda.NewNil(qn)
		case qn.Local == "time":
			v.Value = xmlda.NewTime(v.received)
		default:
			v.Value = xmlda.NewDate(v.received)
		}
	case "duration":
		if v.Value.Type() != xmlda.TypeString {
			return nil
		}
		if v.Value.IsNil() {
			v.Value = xmlda.NewNil(qn)
			return nil
		}
		lit, err := v.Value.StringValue()
		if err != nil {
			return fmt.Errorf("xmlda: ValueTypeQualifier %s on a value that holds no literal", qn)
		}
		d, err := xmlda.NewDuration(lexical.Collapse(lit)) // the whitespace was only part of the string
		if err != nil {
			return fmt.Errorf("xmlda: ValueTypeQualifier %s, but %q is not a valid xsd:duration literal", qn, lexical.Shortened(lit))
		}
		v.Value = d
	}
	return nil
}
