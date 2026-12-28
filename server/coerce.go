package server

import (
	"errors"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// coerceToReqType converts v to the type named by reqType (Read's and
// Subscribe's optional ReqType, REQ-TYPE-006). A nil reqType, the zero QName
// (a blank attribute), or one naming "anyType" means no conversion is
// requested — v is returned unchanged, as it is if reqType names the type v
// already has.
//
// Which conversions there are, and with what result, is documented at
// xmlda.Value.ConvertTo. Callers map a false return to the code
// coercionError gives.
func coerceToReqType(v xmlda.Value, reqType *xmlda.QName) (xmlda.Value, bool) {
	if reqType == nil || reqType.IsZero() || reqType.Local == "anyType" {
		return v, true
	}
	out, err := convertToType(v, *reqType)
	return out, err == nil
}

// convertToType is xmlda.Value.ConvertTo for a type given by its QName.
func convertToType(v xmlda.Value, t xmlda.QName) (xmlda.Value, error) {
	// The type the value already has needs no conversion, whichever type
	// that is: an array, a quality and a vendor's own type included.
	if t == v.TypeName() {
		return v, nil
	}
	// The namespace is part of the type's identity. Matching on the local
	// name alone would take "vendor:int" for xsd:int, a type this server
	// does not know.
	if t.Space != xmlda.XSDNamespace {
		return xmlda.Value{}, xmlda.ErrNotConvertible
	}
	return v.ConvertTo(xmlda.ScalarType(t.Local))
}

// undefinedType reports whether reqType names a type in the namespace of XML
// Schema or of OPC XML-DA that is not defined there, so that no value can ever
// be converted to it. "anyType" is none, as in coerceToReqType. A vendor's type
// and the types of XML Schema that the protocol does not list may be the item's
// own, which is a matter of its value.
func undefinedType(reqType *xmlda.QName) bool {
	if reqType == nil || reqType.Local == "anyType" || reqType.Space != xmlda.XSDNamespace && reqType.Space != xmlda.Namespace {
		return false
	}
	return xmlda.NewNil(*reqType).CheckEncodable() != nil
}

// coercionError returns the result code for an item whose value v
// coerceToReqType could not convert to reqType: E_RANGE ("The value was out
// of range", §3.1.9 p.38) if the types convert but this value does not fit,
// and otherwise E_BADTYPE. §3.3.2 p.50 lists both for a Read.
func coercionError(v xmlda.Value, reqType xmlda.QName) xmlda.ErrorCode {
	_, err := convertToType(v, reqType)
	return conversionCode(err)
}

// conversionCode is the result code for an error of convertToType.
func conversionCode(err error) xmlda.ErrorCode {
	if errors.Is(err, xmlda.ErrValueOutOfRange) {
		return xmlda.ErrRange
	}
	return xmlda.ErrBadType
}

// applyReqType applies an item's requested type to one outcome on its way
// to the wire, for Read as for subscriptions.
//
// Coercion lives here rather than in the subscription engine on purpose:
// it is pure xmlda.Value logic with no bearing on scheduling, buffering
// or change detection, and the engine stores every sample in the
// backend's native type. Both Subscribe's initial values and every
// SubscriptionPolledRefresh entry pass through this one function, so a
// subscription cannot report one type at creation and another later.
//
// A value that cannot be converted becomes E_BADTYPE or E_RANGE with no
// value, the same outcome Read produces (REQ-TYPE-006).
func applyReqType(sample backend.ItemSample, haveSample bool, resultID xmlda.ErrorCode, reqType *xmlda.QName) (backend.ItemSample, bool, xmlda.ErrorCode) {
	if !haveSample || reqType == nil {
		return sample, haveSample, resultID
	}
	if undefinedType(reqType) {
		return backend.ItemSample{}, false, xmlda.ErrBadType
	}
	// A Bad-quality item with no last-known value carries no value to
	// coerce — xmlda.NewNil(typ) by contract, or an unconstructed Value
	// from a backend that skipped that step. Coercion would fail on the
	// missing value and report E_BADTYPE, telling the client "wrong type"
	// where "sensor unreadable" is the truth, and discarding the Quality
	// that carried it. The requested type is simply not applicable here.
	// Nor is it to a value that stays here because of its quality.
	if !valueIsSent(sample) {
		return sample, haveSample, resultID
	}
	if reqType.IsZero() || reqType.Local == "anyType" {
		return sample, true, resultID // as in coerceToReqType
	}
	coerced, err := convertToType(sample.Value, *reqType)
	if err != nil {
		return backend.ItemSample{}, false, conversionCode(err)
	}
	sample.Value = coerced
	return sample, true, resultID
}
