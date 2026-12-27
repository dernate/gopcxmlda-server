package xmlda

import (
	"encoding/xml"
	"fmt"
)

// ReadRequestItem is one requested item in a Read operation (§3.1.4,
// §3.3.1). Params carries the item-level hierarchical parameters
// (ItemPath, ReqType, MaxAge); see ItemParams.
type ReadRequestItem struct {
	Params           ItemParams
	ItemName         string
	ClientItemHandle string
	// DecodeErr is non-nil when this item's own attributes could not be
	// interpreted (see ItemDecodeError). The item is still present, with
	// whatever was parseable, so the server layer can report the
	// condition as this one item's ResultID instead of faulting the whole
	// request. Always an *ItemDecodeError when non-nil.
	DecodeErr error
}

// MarshalXML implements xml.Marshaler.
func (it ReadRequestItem) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	return marshalRequestItem(e, start, it.Params, it.ItemName, it.ClientItemHandle)
}

// UnmarshalXML implements xml.Unmarshaler.
func (it *ReadRequestItem) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	p, itemName, clientItemHandle, decodeErr, err := decodeRequestItem(d, start)
	if err != nil {
		return err
	}
	it.Params, it.ItemName, it.ClientItemHandle, it.DecodeErr = p, itemName, clientItemHandle, decodeErr
	return nil
}

// ReadItemList is Read's <ItemList> element: list-level hierarchical
// Params plus the requested items. At least one item is required
// (REQ-READ-002); an empty list is a request-validation concern handled
// by the server layer, not by this type.
type ReadItemList struct {
	Params ItemParams
	Items  []ReadRequestItem
}

// MarshalXML implements xml.Marshaler.
func (l ReadItemList) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	start.Attr = mergeAttrs(start.Attr, encodeItemParamsAttrs(e, l.Params)...)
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
func (l *ReadItemList) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	p, err := decodeItemParamsAttrs(d, start.Attr)
	if err != nil {
		return err
	}
	l.Params = p
	items, err := decodeRepeatedElements[ReadRequestItem](d, "Items", "ItemList")
	if err != nil {
		return err
	}
	l.Items = items
	return nil
}

// ReadRequest is the request for the Read operation (§3.3.1, p.47). Params
// carries the request-level hierarchical parameters.
type ReadRequest struct {
	Params   ItemParams
	Options  RequestOptions
	ItemList ReadItemList
}

// MarshalXML implements xml.Marshaler.
func (r ReadRequest) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	start.Name = xml.Name{Local: "Read"}
	start.Attr = mergeAttrs(start.Attr, encodeItemParamsAttrs(e, r.Params)...)
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	if err := e.EncodeElement(r.Options, xml.StartElement{Name: xml.Name{Local: "Options"}}); err != nil {
		return err
	}
	if err := e.EncodeElement(r.ItemList, xml.StartElement{Name: xml.Name{Local: "ItemList"}}); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler.
func (r *ReadRequest) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	p, err := decodeItemParamsAttrs(d, start.Attr)
	if err != nil {
		return err
	}
	r.Params = p
	var shadow struct {
		Options  atMostOne[RequestOptions] `xml:"http://opcfoundation.org/webservices/XMLDA/1.0/ Options"`
		ItemList atMostOne[ReadItemList]   `xml:"http://opcfoundation.org/webservices/XMLDA/1.0/ ItemList"`
	}
	if err := d.DecodeElement(&shadow, &start); err != nil {
		return fmt.Errorf("xmlda: decoding Read request: %w", err)
	}
	r.Options = shadow.Options.v
	r.ItemList = shadow.ItemList.v
	return nil
}

// ReadResponse is the response for the Read operation (§3.3.2, pp.48-50).
// RItemList's item count and order must match the request
// (REQ-READ-003).
type ReadResponse struct {
	XMLName   xml.Name      `xml:"http://opcfoundation.org/webservices/XMLDA/1.0/ ReadResponse"`
	Result    ReplyBase     `xml:"ReadResult"`
	RItemList ItemValueList `xml:"RItemList"`
	Errors    Errors        `xml:"Errors"`
}
