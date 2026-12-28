package xmlda

import (
	"encoding/xml"
	"fmt"
	"strconv"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
)

// RequestOptions carries the common per-request options accepted by Read,
// Write, Subscribe, and SubscriptionPolledRefresh (§3.1.6, pp.34-36).
// Bool fields are pointers so "not specified on the wire" (apply the
// documented default) is distinguishable from "explicitly set to false".
type RequestOptions struct {
	// ReturnErrorText requests human-readable Errors text. Default: true.
	ReturnErrorText *bool
	// ReturnDiagnosticInfo requests verbose, non-deduplicated per-item
	// diagnostic text. Default: false.
	ReturnDiagnosticInfo *bool
	// ReturnItemTime requests each item's Timestamp. Default: false.
	ReturnItemTime *bool
	// ReturnItemPath requests each item's ItemPath be echoed. Default: false.
	ReturnItemPath *bool
	// ReturnItemName requests each item's ItemName be echoed. Default: false.
	ReturnItemName *bool
	// RequestDeadline is an absolute UTC deadline for the request.
	//
	// Neither this field nor any other dateTime in this package is
	// decoded through a plain time.Time struct field: encoding/xml would
	// route it through time.Time.UnmarshalText, which accepts only
	// RFC 3339 and so rejects a conforming xsd:dateTime that omits the
	// (optional) timezone offset. UnmarshalXML below goes through
	// wireTime instead.
	RequestDeadline *time.Time
	// ClientRequestHandle is echoed back in the response's ReplyBase.
	ClientRequestHandle string
	// LocaleID requests a specific locale for locale-sensitive text/values.
	// "" is either none or the invariant locale, see RequestedLocaleID.
	LocaleID string

	localeIDSet bool // the attribute was there, if only blank
}

// RequestedLocaleID returns LocaleID and whether the client sent one at all.
// The two are different requests (§2.4 p.11): an empty LocaleID asks for the
// invariant locale, "a culture insensitive format", while clients that want
// the server's default locale "must not specify any value for the LocaleID".
func (o RequestOptions) RequestedLocaleID() (id string, ok bool) {
	return requestedLocale(o.LocaleID, o.localeIDSet)
}

// MarshalXML implements xml.Marshaler.
//
// It exists so RequestDeadline goes out in this library's single
// canonical wire time form (lexical.FormatDateTime: UTC, millisecond precision)
// rather than through time.Time's own MarshalText, which encoding/xml
// would otherwise call for an ",attr" field and which emits the process's
// local offset and nanosecond precision.
func (o RequestOptions) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	addBool := func(local string, p *bool) {
		if p != nil {
			start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: local}, Value: strconv.FormatBool(*p)})
		}
	}
	addBool("ReturnErrorText", o.ReturnErrorText)
	addBool("ReturnDiagnosticInfo", o.ReturnDiagnosticInfo)
	addBool("ReturnItemTime", o.ReturnItemTime)
	addBool("ReturnItemPath", o.ReturnItemPath)
	addBool("ReturnItemName", o.ReturnItemName)
	if o.RequestDeadline != nil {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "RequestDeadline"}, Value: lexical.FormatDateTime(*o.RequestDeadline)})
	}
	if o.ClientRequestHandle != "" {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "ClientRequestHandle"}, Value: o.ClientRequestHandle})
	}
	if _, ok := o.RequestedLocaleID(); ok {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "LocaleID"}, Value: o.LocaleID})
	}
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

// UnmarshalXML implements xml.Unmarshaler. RequestDeadline is read
// through wireTime so the full xsd:dateTime lexical space is accepted, and
// the booleans through boolAttr, because a struct tag makes a blank one
// false whatever its default is.
func (o *RequestOptions) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var shadow struct {
		RequestDeadline     *wireTime `xml:"RequestDeadline,attr"`
		ClientRequestHandle string    `xml:"ClientRequestHandle,attr"`
	}
	start.Attr = ownAttrs(start.Attr)
	if err := d.DecodeElement(&shadow, &start); err != nil {
		return fmt.Errorf("xmlda: decoding <%s>: %w", start.Name.Local, attributeError(start, err))
	}
	*o = RequestOptions{
		RequestDeadline:     shadow.RequestDeadline.timePtr(),
		ClientRequestHandle: shadow.ClientRequestHandle,
	}
	o.LocaleID, o.localeIDSet = attrValue(start.Attr, xml.Name{Local: "LocaleID"})
	for _, f := range []struct {
		name string
		to   **bool
	}{
		{"ReturnErrorText", &o.ReturnErrorText},
		{"ReturnDiagnosticInfo", &o.ReturnDiagnosticInfo},
		{"ReturnItemTime", &o.ReturnItemTime},
		{"ReturnItemPath", &o.ReturnItemPath},
		{"ReturnItemName", &o.ReturnItemName},
	} {
		var err error
		if *f.to, err = boolAttr(start.Attr, f.name); err != nil {
			return fmt.Errorf("xmlda: decoding <%s>: %w", start.Name.Local, err)
		}
	}
	return nil
}

func boolOrDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// ReturnErrorTextOrDefault returns ReturnErrorText, or its default (true)
// if unset.
func (o RequestOptions) ReturnErrorTextOrDefault() bool {
	return boolOrDefault(o.ReturnErrorText, true)
}

// ReturnDiagnosticInfoOrDefault returns ReturnDiagnosticInfo, or its
// default (false) if unset.
func (o RequestOptions) ReturnDiagnosticInfoOrDefault() bool {
	return boolOrDefault(o.ReturnDiagnosticInfo, false)
}

// ReturnItemTimeOrDefault returns ReturnItemTime, or its default (false)
// if unset.
func (o RequestOptions) ReturnItemTimeOrDefault() bool {
	return boolOrDefault(o.ReturnItemTime, false)
}

// ReturnItemPathOrDefault returns ReturnItemPath, or its default (false)
// if unset.
func (o RequestOptions) ReturnItemPathOrDefault() bool {
	return boolOrDefault(o.ReturnItemPath, false)
}

// ReturnItemNameOrDefault returns ReturnItemName, or its default (false)
// if unset.
func (o RequestOptions) ReturnItemNameOrDefault() bool {
	return boolOrDefault(o.ReturnItemName, false)
}
