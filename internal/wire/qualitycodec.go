package wire

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// QualityElement is a quality as an element of a message.
type QualityElement struct{ Quality xmlda.OPCQuality }

// MarshalXML implements xml.Marshaler, matching the observed wire shape
// (testdata/responses/subscribe_680.response.xml):
// <Quality LimitField="none" QualityField="good" VendorField="0" xsi:type="opc:OPCQuality"/>.
//
// An attribute is written for each field that was set, also if it was set to
// its default. The accessors do not tell that apart, but == does.
func (q QualityElement) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	quality, limit, vendor := q.Quality.QualityField(), q.Quality.LimitField(), q.Quality.VendorField()
	if err := q.Quality.CheckEncodable(); err != nil {
		return err
	}
	start.Attr = mergeAttrs(start.Attr, typeAttrs(e, start.Attr, xmlda.QName{Space: xmlda.Namespace, Local: "OPCQuality"})...)
	if q.Quality != xmlda.NewQuality("", limit, vendor) && q.Quality != xmlda.NewQuality("", "", vendor) {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "QualityField"}, Value: string(quality)})
	}
	if q.Quality != xmlda.NewQuality(quality, "", vendor) && q.Quality != xmlda.NewQuality("", "", vendor) {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "LimitField"}, Value: string(limit)})
	}
	if vendor != 0 {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "VendorField"}, Value: strconv.Itoa(int(vendor))})
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler.
//
// The element is consumed first, before any attribute is validated, so
// that a rejected VendorField still leaves the decoder positioned after
// this element's end tag. ItemValue.UnmarshalXML's own token loop depends
// on that: it records a bad Quality as one item's condition and carries
// on with the next item, which it can only do if the stream is where it
// expects.
func (q *QualityElement) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	contentErr := noContent(d, errors.New("xmlda: a quality consists of attributes, but the element has content"))
	*q = QualityElement{}
	var quality xmlda.QualityField
	var limit xmlda.LimitField
	var vendor uint8
	// A blank attribute is a missing one (§3.1.2 p.28), which leaves the
	// schema's default.
	if v, ok := enumAttr(start.Attr, "QualityField"); ok {
		quality = xmlda.QualityField(v)
		if xmlda.NewQuality(quality, "", 0).CheckEncodable() != nil {
			return fmt.Errorf("xmlda: %q is not a QualityField", lexical.Shortened(v))
		}
	}
	if v, ok := enumAttr(start.Attr, "LimitField"); ok {
		limit = xmlda.LimitField(v)
		if xmlda.NewQuality("", limit, 0).CheckEncodable() != nil {
			return fmt.Errorf("xmlda: %q is not a LimitField", lexical.Shortened(v))
		}
	}
	if v, ok := presentAttr(start.Attr, "VendorField"); ok {
		u, err := parseUnsigned(v, 8)
		if err != nil {
			return fmt.Errorf("xmlda: invalid Quality VendorField %q: %w", lexical.Shortened(v), lexical.ShortenedCause(err))
		}
		vendor = uint8(u)
	}
	q.Quality = xmlda.NewQuality(quality, limit, vendor)
	return contentErr
}
