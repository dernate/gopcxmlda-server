package clientintegration

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda"
)

// TestRealClient_ValueTypesRoundTrip writes one value of every type through
// the real client and reads it back. It covers both directions of the
// server's value codec against an implementation that shares no code with
// it: what the server decodes from the client's Write it has to encode
// again, in a form the client accepts, in the Write reply and in a Read.
func TestRealClient_ValueTypesRoundTrip(t *testing.T) {
	at := time.Date(2026, 3, 14, 15, 9, 26, 500_000_000, time.UTC)
	day := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	clock := time.Date(0, 1, 1, 15, 9, 26, 0, time.UTC)
	// The date with which the server transmits a time of day.
	clockSent := time.Date(1899, 12, 30, 15, 9, 26, 0, time.UTC)

	// The Go types on the reading side are the client's decoding table, see
	// gopcxmlda.TValue; they differ between scalars and array elements.
	tests := []struct {
		xmlType string
		write   any
		want    any
	}{
		{"boolean", true, true},
		{"byte", -128, int16(-128)},
		{"unsignedByte", 255, uint16(255)},
		{"short", -32768, int16(-32768)},
		{"unsignedShort", 65535, uint16(65535)},
		{"int", -2147483648, -2147483648},
		{"unsignedInt", uint64(4294967295), uint64(4294967295)},
		{"long", int64(-9223372036854775808), int64(-9223372036854775808)},
		{"unsignedLong", uint64(18446744073709551615), uint64(18446744073709551615)},
		{"float", float32(1.5), float32(1.5)},
		{"double", 1.7976931348623157e308, 1.7976931348623157e308},
		{"decimal", "12345.6789", 12345.6789},
		{"string", " a <b> & \"c\" ü\n", " a <b> & \"c\" ü\n"},
		{"dateTime", at, at},
		{"date", day, day},
		{"time", clock, clockSent},
		{"duration", "P1DT2H3M4.5S", "P1DT2H3M4.5S"},
		{"base64Binary", []byte{0, 1, 254, 255}, []byte{0, 1, 254, 255}},
		{"ArrayOfBoolean", []bool{true, false}, []any{true, false}},
		{"ArrayOfByte", []int8{-128, 127}, []any{int8(-128), int8(127)}},
		{"ArrayOfShort", []int16{-1, 2}, []any{int16(-1), int16(2)}},
		{"ArrayOfUnsignedShort", []uint16{1, 65535}, []any{uint16(1), uint16(65535)}},
		{"ArrayOfInt", []int32{-1, 2}, []any{-1, 2}},
		{"ArrayOfUnsignedInt", []uint32{1, 4294967295}, []any{uint(1), uint(4294967295)}},
		{"ArrayOfLong", []int64{-1, 2}, []any{int64(-1), int64(2)}},
		{"ArrayOfUnsignedLong", []uint64{1, 2}, []any{uint64(1), uint64(2)}},
		{"ArrayOfFloat", []float32{1.5, -2}, []any{float32(1.5), float32(-2)}},
		{"ArrayOfDouble", []float64{1.5, -2}, []any{1.5, -2.0}},
		{"ArrayOfDecimal", []float64{1.5, -2}, []any{1.5, -2.0}},
		{"ArrayOfString", []string{"a", "", "c"}, []any{"a", "", "c"}},
		{"ArrayOfDateTime", []time.Time{at, day}, []any{at, day}},
		{"ArrayOfAnyType", []any{true, "x", []int32{7}}, []any{true, "x", []any{7}}},
	}

	// "time, and date are transmitted as dateTime while duration is
	// transmitted as a string", named by a ValueTypeQualifier (§2.7.1 p.24).
	// The client writes them with their own type, which is accepted too.
	transmittedAs := map[string]string{"time": "dateTime", "date": "dateTime", "duration": "string"}

	client, _ := newVariantServer(t)
	ctx := context.Background()

	for _, tt := range tests {
		t.Run(tt.xmlType, func(t *testing.T) {
			// times compare by instant; the zone representation may differ.
			check := func(source string, items []gopcxmlda.TItem) {
				t.Helper()
				if len(items) != 1 || items[0].Error != "" {
					t.Fatalf("%s: got %+v, want one successful item", source, items)
				}
				v := items[0].Value
				wantType, qualifier := tt.xmlType, ""
				if as, ok := transmittedAs[tt.xmlType]; ok {
					wantType, qualifier = as, "xsd:"+tt.xmlType
				}
				if v.Type != wantType || items[0].ValueTypeQualifier != qualifier {
					t.Errorf("%s: got type %q with qualifier %q, want %q with %q",
						source, v.Type, items[0].ValueTypeQualifier, wantType, qualifier)
				}
				if !reflect.DeepEqual(inUTC(v.Value), tt.want) {
					t.Errorf("%s: got value %#v, want %#v", source, v.Value, tt.want)
				}
			}

			crh, cih := newHandles(t, 1)
			written, err := client.Write(ctx, []gopcxmlda.TItem{{
				ItemName: "Demo/Message",
				Value:    gopcxmlda.TValue{Type: tt.xmlType, Value: tt.write},
			}}, &crh, &cih, "", clientOptions())
			if err != nil {
				t.Fatalf("Write: %v", err)
			}
			check("Write reply", written.Response.ItemList.Items)

			crhRead, cihRead := newHandles(t, 1)
			read, err := client.Read(ctx, []gopcxmlda.TItem{{ItemName: "Demo/Message"}},
				&crhRead, &cihRead, "", clientOptions())
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			check("Read", read.Response.ItemList.Items)
		})
	}
}

// inUTC returns v with every time.Time in it converted to UTC.
func inUTC(v any) any {
	switch value := v.(type) {
	case time.Time:
		return value.UTC()
	case []any:
		out := make([]any, len(value))
		for i, element := range value {
			out[i] = inUTC(element)
		}
		return out
	}
	return v
}

// TestRealClient_QualifiedValueCanBeWrittenBack writes what a Read returned
// for a time, a date and a duration, qualifier included, and reads it again.
func TestRealClient_QualifiedValueCanBeWrittenBack(t *testing.T) {
	client, _ := newVariantServer(t)
	ctx := context.Background()
	for typ, value := range map[string]any{
		"time":     time.Date(0, 1, 1, 15, 9, 26, 0, time.UTC),
		"date":     time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC),
		"duration": "P1DT2H",
	} {
		t.Run(typ, func(t *testing.T) {
			write := func(item gopcxmlda.TItem) {
				t.Helper()
				crh, cih := newHandles(t, 1)
				if _, err := client.Write(ctx, []gopcxmlda.TItem{item}, &crh, &cih, "", clientOptions()); err != nil {
					t.Fatalf("Write: %v", err)
				}
			}
			read := func() gopcxmlda.TItem {
				t.Helper()
				crh, cih := newHandles(t, 1)
				got, err := client.Read(ctx, []gopcxmlda.TItem{{ItemName: "Demo/Message"}}, &crh, &cih, "", clientOptions())
				if err != nil || len(got.Response.ItemList.Items) != 1 {
					t.Fatalf("Read: %v, %+v", err, got)
				}
				return got.Response.ItemList.Items[0]
			}
			write(gopcxmlda.TItem{ItemName: "Demo/Message", Value: gopcxmlda.TValue{Type: typ, Value: value}})
			first := read()
			write(gopcxmlda.TItem{ItemName: "Demo/Message", Value: first.Value, ValueTypeQualifier: first.ValueTypeQualifier})
			second := read()
			if second.ValueTypeQualifier != "xsd:"+typ || !reflect.DeepEqual(inUTC(second.Value.Value), inUTC(first.Value.Value)) {
				t.Errorf("got %+v, want %+v", second, first)
			}
		})
	}
}

// TestRealClient_GetStatusLists checks the two repeatable elements of
// GetStatus, which the client collects completely.
func TestRealClient_GetStatusLists(t *testing.T) {
	client, _ := newTestServer(t)
	crh, _ := newHandles(t, 0)

	got, err := client.GetStatus(context.Background(), &crh, "")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	versions := got.Response.Status.SupportedInterfaceVersionList
	if !reflect.DeepEqual(versions, []string{"XML_DA_Version_1_0"}) {
		t.Errorf("got SupportedInterfaceVersions %q, want XML_DA_Version_1_0", versions)
	}
	if len(got.Response.Status.SupportedLocaleIDList) == 0 {
		t.Errorf("got no SupportedLocaleIDs")
	}
}

// TestRealClient_BrowseContinuation walks a truncated Browse to its end with
// the continuation points the server hands out.
func TestRealClient_BrowseContinuation(t *testing.T) {
	client, _ := newTestServer(t)
	ctx := context.Background()

	options := gopcxmlda.TBrowseOptions{ItemName: "Demo", MaxElementsReturned: 1}
	seen := map[string]int{}
	for call := 0; ; call++ {
		if call > 10 {
			t.Fatalf("Browse did not finish, got %v", seen)
		}
		var crh string
		got, err := client.Browse(ctx, "", &crh, "", options)
		if err != nil {
			t.Fatalf("Browse: %v", err)
		}
		if len(got.Response.Elements) != 1 {
			t.Fatalf("got %d elements, want MaxElementsReturned=1", len(got.Response.Elements))
		}
		seen[got.Response.Elements[0].Name]++
		options.ContinuationPoint = got.Response.ContinuationPoint
		if options.ContinuationPoint == "" {
			break
		}
		if more := got.Response.MoreElements; more != "true" && more != "1" {
			t.Errorf("got MoreElements %q next to a ContinuationPoint, want true", more)
		}
	}
	want := map[string]int{"Counter": 1, "Temperature": 1, "Switch": 1, "Message": 1, "Readings": 1}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("got elements %v, want each of %v once", seen, want)
	}
}

// TestRealClient_ErrorsAreTyped checks that the server's two ways of
// reporting a failure arrive as the client's corresponding error types: a
// ResultID with its <Errors> text, and a SOAP fault.
func TestRealClient_ErrorsAreTyped(t *testing.T) {
	client, _ := newTestServer(t)
	ctx := context.Background()

	t.Run("ResultID", func(t *testing.T) {
		crh, cih := newHandles(t, 2)
		_, err := client.Read(ctx, []gopcxmlda.TItem{{ItemName: "Demo/Switch"}, {ItemName: "No/Such/Tag"}},
			&crh, &cih, "", clientOptions())
		var opcErr *gopcxmlda.OpcResponseError
		if !errors.As(err, &opcErr) {
			t.Fatalf("got error %v, want an *OpcResponseError", err)
		}
		if len(opcErr.Items) != 1 {
			t.Fatalf("got failed items %+v, want only the unknown one", opcErr.Items)
		}
		item := opcErr.Items[0]
		if item.ItemName != "No/Such/Tag" || item.ClientItemHandle != cih[1] || !item.Failed() ||
			!gopcxmlda.SameResultID(item.ResultID, "E_UNKNOWNITEMNAME") {
			t.Errorf("got %+v, want E_UNKNOWNITEMNAME for the second item", item)
		}
		if item.Text == "" {
			t.Errorf("got no <Errors> text for %s", item.ResultID)
		}
	})

	t.Run("SoapFault", func(t *testing.T) {
		var crh string
		_, err := client.SubscriptionPolledRefresh(ctx, "no-such-handle", 0, "", &crh,
			clientOptions(), gopcxmlda.TServerTime{UseClientTime: true})
		var fault *gopcxmlda.SoapFaultError
		if !errors.As(err, &fault) {
			t.Fatalf("got %v, want a *SoapFaultError", err)
		}
		if !gopcxmlda.SameResultID(fault.FaultCode, "E_NOSUBSCRIPTION") {
			t.Errorf("got fault code %q, want E_NOSUBSCRIPTION", fault.FaultCode)
		}
	})
}
