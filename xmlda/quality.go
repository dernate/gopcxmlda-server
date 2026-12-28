package xmlda

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// QualityField is the OPC quality indicator, per §3.1.5 of the
// specification.
type QualityField string

// Standard QualityField values (16 total, per §3.1.5).
const (
	QualityBad                        QualityField = "bad"
	QualityBadConfigurationError      QualityField = "badConfigurationError"
	QualityBadNotConnected            QualityField = "badNotConnected"
	QualityBadDeviceFailure           QualityField = "badDeviceFailure"
	QualityBadSensorFailure           QualityField = "badSensorFailure"
	QualityBadLastKnownValue          QualityField = "badLastKnownValue"
	QualityBadCommFailure             QualityField = "badCommFailure"
	QualityBadOutOfService            QualityField = "badOutOfService"
	QualityBadWaitingForInitialData   QualityField = "badWaitingForInitialData"
	QualityUncertain                  QualityField = "uncertain"
	QualityUncertainLastUsableValue   QualityField = "uncertainLastUsableValue"
	QualityUncertainSensorNotAccurate QualityField = "uncertainSensorNotAccurate"
	QualityUncertainEUExceeded        QualityField = "uncertainEUExceeded"
	QualityUncertainSubNormal         QualityField = "uncertainSubNormal"
	QualityGood                       QualityField = "good" // wire default
	QualityGoodLocalOverride          QualityField = "goodLocalOverride"
)

// LimitField is the OPC limit indicator, per §3.1.5 of the specification.
type LimitField string

// Standard LimitField values (4 total, per §3.1.5).
const (
	LimitNone     LimitField = "none" // wire default
	LimitLow      LimitField = "low"
	LimitHigh     LimitField = "high"
	LimitConstant LimitField = "constant"
)

// OPCQuality is the quality of an item value, per §3.1.5. The zero
// OPCQuality is Good/None/0, matching the specification's own wire
// defaults (a Good-quality value may omit the QualityField attribute
// entirely — REQ-QUALITY-002).
//
// Compare two of them by their fields or with Value.Equal: a field that was
// never set and one that was set to its default mean the same, but are
// different for ==.
type OPCQuality struct {
	// "" if not set, which is sent as no attribute.
	qualityField QualityField
	limitField   LimitField
	vendorField  uint8
}

// NewGoodQuality returns the default Good/None/0 quality.
func NewGoodQuality() OPCQuality { return OPCQuality{} }

// NewQuality returns an OPCQuality with the given fields. An empty q or l is
// the default, good or none.
//
// Only the constants of this package are possible values. CheckEncodable
// reports others, which cannot be sent.
func NewQuality(q QualityField, l LimitField, vendor uint8) OPCQuality {
	return OPCQuality{qualityField: q, limitField: l, vendorField: vendor}
}

// QualityField returns q's quality indicator, defaulting to Good if not
// explicitly set (REQ-QUALITY-002).
func (q OPCQuality) QualityField() QualityField {
	if q.qualityField == "" {
		return QualityGood
	}
	return q.qualityField
}

// LimitField returns q's limit indicator, defaulting to None if not
// explicitly set.
func (q OPCQuality) LimitField() LimitField {
	if q.limitField == "" {
		return LimitNone
	}
	return q.limitField
}

// VendorField returns q's vendor-specific quality bits (0 by default).
func (q OPCQuality) VendorField() uint8 { return q.vendorField }

// definedQualities and definedLimits are the closed lists of §3.1.5 p.30,
// which the schema declares as enumerations.
var (
	definedQualities = map[QualityField]bool{
		QualityBad: true, QualityBadConfigurationError: true, QualityBadNotConnected: true,
		QualityBadDeviceFailure: true, QualityBadSensorFailure: true, QualityBadLastKnownValue: true,
		QualityBadCommFailure: true, QualityBadOutOfService: true, QualityBadWaitingForInitialData: true,
		QualityUncertain: true, QualityUncertainLastUsableValue: true, QualityUncertainSensorNotAccurate: true,
		QualityUncertainEUExceeded: true, QualityUncertainSubNormal: true,
		QualityGood: true, QualityGoodLocalOverride: true,
	}
	definedLimits = map[LimitField]bool{LimitNone: true, LimitLow: true, LimitHigh: true, LimitConstant: true}
)

// CheckEncodable reports whether q can be put on the wire: whether both of
// its fields hold a value the specification defines. The server package makes
// this check for every quality a backend returns, as it does for its values,
// see Value.CheckEncodable.
func (q OPCQuality) CheckEncodable() error {
	if !definedQualities[q.QualityField()] || !definedLimits[q.LimitField()] {
		return errors.New("xmlda: it uses a quality or limit the specification does not define")
	}
	return nil
}

// IsGood reports whether q's QualityField is good or goodLocalOverride.
func (q OPCQuality) IsGood() bool {
	qf := q.QualityField()
	return qf == QualityGood || qf == QualityGoodLocalOverride
}

// IsBad reports whether q's QualityField has the "bad" prefix.
func (q OPCQuality) IsBad() bool {
	return strings.HasPrefix(string(q.QualityField()), "bad")
}

// IsUncertain reports whether q's QualityField has the "uncertain" prefix.
func (q OPCQuality) IsUncertain() bool {
	return strings.HasPrefix(string(q.QualityField()), "uncertain")
}

// ResolveValuePresence implements the quality-driven value-presence rule
// from §3.1.5 p.32 (REQ-QUALITY-002/003/004). Good and Uncertain quality
// require a Value element to be present (Uncertain still requires a
// "reasonable" value). For Bad, "the server will NOT return a value", except
// for a last known one, which the quality then has to say: "If 'Last Known
// Value' is available QualityField = 'badLastKnownValue'". haveLastKnown is
// whether there is a value at all; with any other bad quality it is not one
// to return, whatever it is.
//
// This is independent of, and evaluated
// separately from, RequestOptions.ReturnItemTime (which gates Timestamp
// presence, not Value presence) — see docs/architecture/data-flow.md.
func ResolveValuePresence(q OPCQuality, haveLastKnown bool) bool {
	if q.IsBad() {
		return haveLastKnown && q.QualityField() == QualityBadLastKnownValue
	}
	return true
}

// MarshalXML implements xml.Marshaler, matching the observed wire shape
// (testdata/responses/subscribe_680.response.xml):
// <Quality LimitField="none" QualityField="good" VendorField="0" xsi:type="opc:OPCQuality"/>.
func (q OPCQuality) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	if err := q.CheckEncodable(); err != nil {
		return err
	}
	start.Attr = mergeAttrs(start.Attr, typeAttrs(e, start.Attr, QName{Space: Namespace, Local: "OPCQuality"})...)
	if q.qualityField != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "QualityField"}, Value: string(q.qualityField)})
	}
	if q.limitField != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "LimitField"}, Value: string(q.limitField)})
	}
	if q.vendorField != 0 {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "VendorField"}, Value: strconv.Itoa(int(q.vendorField))})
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
func (q *OPCQuality) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	contentErr := noContent(d, errors.New("xmlda: a quality consists of attributes, but the element has content"))
	*q = OPCQuality{}
	// A blank attribute is a missing one (§3.1.2 p.28), which leaves the
	// schema's default.
	if v, ok := presentAttr(start.Attr, "QualityField"); ok {
		qf := QualityField(v)
		if !definedQualities[qf] {
			return fmt.Errorf("xmlda: %q is not a QualityField", v)
		}
		q.qualityField = qf
	}
	if v, ok := presentAttr(start.Attr, "LimitField"); ok {
		lf := LimitField(v)
		if !definedLimits[lf] {
			return fmt.Errorf("xmlda: %q is not a LimitField", v)
		}
		q.limitField = lf
	}
	if v, ok := presentAttr(start.Attr, "VendorField"); ok {
		u, err := parseUnsigned(v, 8)
		if err != nil {
			return fmt.Errorf("xmlda: invalid Quality VendorField %q: %w", v, err)
		}
		q.vendorField = uint8(u)
	}
	return contentErr
}
