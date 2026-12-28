package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestQualifiedTypes writes a time, a date and a duration in the form
// §2.7.1 p.24 has them transmitted in and with their own type, which older
// versions of this library sent, and reads and subscribes to them. The
// answer is the specified form in every operation with an ItemValue.
func TestQualifiedTypes(t *testing.T) {
	for _, tc := range []struct {
		value              xmlda.Value
		attr, direct, sent string
	}{
		{xmlda.NewTime(time.Date(0, 1, 1, 10, 0, 0, 0, time.UTC)), ` ValueTypeQualifier="xsd:time"`,
			`"xsd:time">10:00:00Z<`, `"xsd:dateTime">1899-12-30T10:00:00Z<`},
		{xmlda.NewDate(time.Date(2026, 3, 14, 0, 0, 0, 0, xmlda.NoTimezone)), ` ValueTypeQualifier="xsd:date"`,
			`"xsd:date">2026-03-14<`, `"xsd:dateTime">2026-03-14T00:00:00<`},
		{xmlda.NewDuration("P1D"), ` ValueTypeQualifier="xsd:duration"`,
			`"xsd:duration">P1D<`, `"xsd:string">P1D<`},
	} {
		for _, form := range [][2]string{{tc.attr, tc.sent}, {"", tc.direct}} {
			be, _, reader := newRWBackend(t)
			reader.Set(backend.ItemRef{ItemName: "x"}, xmlda.NewInt32(0))
			h := newTestHandler(t, be, Config{}, clock.Real{})
			responses := map[string]string{
				"Write": readBody(t, postSOAP(t, h, soapEnvelopeOpen+`<Write xmlns="`+xmlda.Namespace+`" xmlns:xsd="`+xmlda.XSDNamespace+
					`" xmlns:xsi="`+wire.XSINamespace+`" ReturnValuesOnReply="true"><ItemList><Items ItemName="x"`+form[0]+
					`><Value xsi:type=`+form[1]+`/Value></Items></ItemList></Write>`+soapEnvelopeClose)),
			}
			got, err := be.Reader.Read(t.Context(), []backend.ReadRequestItem{{Ref: backend.ItemRef{ItemName: "x"}}})
			if err != nil || got[0].Value.Value.Type() != tc.value.Type() || !got[0].Value.Value.Equal(tc.value) {
				t.Errorf("%s: the backend holds %+v (%v), want %+v", form, got, err, tc.value)
			}
			responses["Read"] = readBody(t, postSOAP(t, h, readRequestBody([]string{"x"})))
			responses["Subscribe"] = readBody(t, postSOAP(t, h, subscribeRequestBody("x", "h", true)))
			for op, raw := range responses {
				if !strings.Contains(raw, tc.attr) || !strings.Contains(raw, tc.sent) {
					t.Errorf("%s after writing %s: want%s and %s: %s", op, form, tc.attr, tc.sent, raw)
				}
			}
		}
	}
}
