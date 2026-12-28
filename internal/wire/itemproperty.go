package wire

import (
	"encoding/xml"
	"fmt"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// ItemProperty is one property of an item, used by both Browse and
// GetProperties (§3.1.10).
type ItemProperty struct {
	// Name identifies the property (required).
	Name xmlda.QName
	// Description is a human-readable description of the property.
	Description string
	// ItemPath, together with ItemName, identifies this property as
	// itself a directly readable/writable/subscribable item, if
	// applicable. nil means the property has no such identity.
	ItemPath *string
	// ItemName is the property's own item name, if ItemPath is non-nil.
	ItemName string
	// Value is the property's value, or nil if not requested/returned.
	Value *xmlda.Value
	// ResultID is set if this property could not be retrieved (e.g.
	// E_INVALIDPID); the zero ErrorCode means no abnormal condition.
	ResultID xmlda.ErrorCode
}

// MarshalXML implements xml.Marshaler.
func (p ItemProperty) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	start.Attr = mergeAttrs(start.Attr, qnameAttr(e, start.Attr, "Name", p.Name)...)
	if p.Description != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "Description"}, Value: p.Description})
	}
	if p.ItemPath != nil {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "ItemPath"}, Value: *p.ItemPath})
	}
	if p.ItemName != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "ItemName"}, Value: p.ItemName})
	}
	if !p.ResultID.IsZero() {
		start.Attr = mergeAttrs(start.Attr, qnameAttr(e, start.Attr, "ResultID", p.ResultID.QName)...)
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if p.Value != nil {
		if err := e.EncodeElement(ValueElement{Value: *p.Value}, xml.StartElement{Name: xml.Name{Local: "Value"}}); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler.
func (p *ItemProperty) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	nameRaw, ok := attrValue(start.Attr, xml.Name{Local: "Name"})
	if !ok {
		return fmt.Errorf("xmlda: <%s> is missing a required Name attribute", start.Name.Local)
	}
	resultRaw, hasResult := attrValue(start.Attr, xml.Name{Local: "ResultID"})

	var shadow struct {
		Description string        `xml:"Description,attr"`
		ItemPath    *string       `xml:"ItemPath,attr"`
		ItemName    string        `xml:"ItemName,attr"`
		Value       *ValueElement `xml:"Value"`
	}
	if err := d.DecodeElement(&shadow, &start); err != nil {
		return fmt.Errorf("xmlda: decoding <%s Name=%q>: %w", start.Name.Local, nameRaw, err)
	}

	name, err := resolveQNameIn(d, start.Attr, nameRaw)
	if err != nil {
		return err
	}
	p.Name = name
	p.Description = shadow.Description
	p.ItemPath = shadow.ItemPath
	p.ItemName = shadow.ItemName
	if shadow.Value != nil {
		p.Value = &shadow.Value.Value
	}

	if hasResult {
		rid, err := resolveQNameIn(d, start.Attr, resultRaw)
		if err != nil {
			return err
		}
		p.ResultID = xmlda.ErrorCode{QName: rid}
	}
	return nil
}
