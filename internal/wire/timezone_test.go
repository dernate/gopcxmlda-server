package wire

import (
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestTimeAndDate_KeepTheirTimezone pins that an xsd:time or xsd:date goes
// out with the timezone it came in with, and without one if it had none.
// XSD Part 2 §3.2.8 and §3.2.9 make it part of the value: 10:00:00+02:00
// sent back as 10:00:00 is another point in time, and nothing told the
// client.
func TestTimeAndDate_KeepTheirTimezone(t *testing.T) {
	for _, tc := range []struct{ item, want string }{
		{`<Value xsi:type="xsd:time">10:00:00+02:00</Value>`, "10:00:00+02:00"},
		{`<Value xsi:type="xsd:time">10:00:00.25-05:30</Value>`, "10:00:00.25-05:30"},
		{`<Value xsi:type="xsd:time">10:00:00Z</Value>`, "10:00:00Z"},
		{`<Value xsi:type="xsd:time">10:00:00+00:00</Value>`, "10:00:00Z"},
		{`<Value xsi:type="xsd:time">10:00:00</Value>`, "10:00:00"},
		{`<Value xsi:type="xsd:date">2003-05-27+02:00</Value>`, "2003-05-27+02:00"},
		{`<Value xsi:type="xsd:date">2003-05-27Z</Value>`, "2003-05-27Z"},
		{`<Value xsi:type="xsd:date">2003-05-27</Value>`, "2003-05-27"},
		{`<Value xsi:type="xsd:dateTime" q="time">2003-05-27T10:00:00+02:00</Value>`, "10:00:00+02:00"},
		{`<Value xsi:type="xsd:dateTime" q="time">2003-05-27T10:00:00</Value>`, "10:00:00"},
		{`<Value xsi:type="xsd:dateTime" q="date">2003-05-27T00:00:00+02:00</Value>`, "2003-05-27+02:00"},
		{`<Value xsi:type="xsd:dateTime" q="date">2003-05-27T00:00:00</Value>`, "2003-05-27"},
		// Item timestamps and dateTime values are UTC on the wire; one
		// without a timezone is taken for UTC, as before.
		{`<Value xsi:type="xsd:dateTime">2003-05-27T10:00:00+02:00</Value>`, "2003-05-27T08:00:00.000Z"},
		{`<Value xsi:type="xsd:dateTime">2003-05-27T10:00:00</Value>`, "2003-05-27T10:00:00.000Z"},
	} {
		attr := ""
		for _, q := range []string{"time", "date"} {
			if strings.Contains(tc.item, `q="`+q+`"`) {
				attr = ` ValueTypeQualifier="xsd:` + q + `"`
			}
		}
		var got scopedItems
		if err := decodeFragment([]byte(`<W xmlns:xsi="`+XSINamespace+`" xmlns:xsd="`+xmlda.XSDNamespace+`"><Items`+attr+`>`+tc.item+`</Items></W>`), &got); err != nil {
			t.Fatalf("%s: %v", tc.item, err)
		}
		if got.Items[0].Value == nil {
			t.Fatalf("%s: %v", tc.item, got.Items[0].DecodeErr)
		}
		assertLiteral(t, tc.item, *got.Items[0].Value, tc.want)

		// The same after a backend took the time out and built its own.
		tm, err := got.Items[0].Value.Time()
		if err != nil {
			t.Fatalf("%s: %v", tc.item, err)
		}
		rebuilt := map[xmlda.ScalarType]func(time.Time) xmlda.Value{xmlda.TypeTime: xmlda.NewTime, xmlda.TypeDate: xmlda.NewDate, xmlda.TypeDateTime: xmlda.NewDateTime}
		assertLiteral(t, tc.item+" rebuilt", rebuilt[got.Items[0].Value.Type()](tm), tc.want)
	}
}

func assertLiteral(t *testing.T, name string, v xmlda.Value, want string) {
	t.Helper()
	out, err := xmlMarshalNamed(t, "Value", ValueElement{Value: v})
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	if !strings.Contains(string(out), ">"+want+"<") {
		t.Errorf("%s: got %s, want the literal %s", name, out, want)
	}
}

// TestNewTimeAndNewDate_Timezone pins what the constructors make of a
// time.Time, which always has a location.
func TestNewTimeAndNewDate_Timezone(t *testing.T) {
	berlin := time.FixedZone("CEST", 2*60*60)
	in := func(loc *time.Location) time.Time { return time.Date(2003, 5, 27, 10, 0, 0, 0, loc) }
	assertLiteral(t, "time +02:00", xmlda.NewTime(in(berlin)), "10:00:00+02:00")
	assertLiteral(t, "time UTC", xmlda.NewTime(in(time.UTC)), "10:00:00Z")
	assertLiteral(t, "date +02:00", xmlda.NewDate(in(berlin)), "2003-05-27+02:00")
	assertLiteral(t, "date UTC", xmlda.NewDate(in(time.UTC)), "2003-05-27Z")
	assertLiteral(t, "time without timezone", xmlda.NewTime(in(xmlda.NoTimezone)), "10:00:00")
	assertLiteral(t, "date without timezone", xmlda.NewDate(in(xmlda.NoTimezone)), "2003-05-27")
	// xsd:time has no seconds in its offset, and none beyond 14 hours.
	assertLiteral(t, "local mean time", xmlda.NewTime(in(time.FixedZone("LMT", 53*60+28))), "09:06:32Z")
	assertLiteral(t, "out of range", xmlda.NewTime(in(time.FixedZone("far", 15*60*60))), "19:00:00Z")
	if err := xmlda.NewDate(in(time.FixedZone("far", 15*60*60))).CheckEncodable(); err == nil {
		t.Error("a date with an offset of 15 hours passes CheckEncodable")
	}
}
