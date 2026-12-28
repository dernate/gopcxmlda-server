package memorybackend

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

var counter = backend.ItemRef{ItemName: "Demo/Counter"}

func write(t *testing.T, b *Backend, item backend.WriteRequestItem) backend.Result[backend.WriteOutcome] {
	t.Helper()
	got, err := b.Write(context.Background(), []backend.WriteRequestItem{item})
	if err != nil || len(got) != 1 {
		t.Fatalf("Write: %d results, %v", len(got), err)
	}
	return got[0]
}

func read(t *testing.T, b *Backend, ref backend.ItemRef) backend.ItemSample {
	t.Helper()
	got, err := b.Read(context.Background(), []backend.ReadRequestItem{{Ref: ref}})
	if err != nil || len(got) != 1 {
		t.Fatalf("Read: %d results, %v", len(got), err)
	}
	return got[0].Value
}

// TestWrite_KeepsTheItemsType: an item has one type, to which what is written
// is converted, or it is refused (§3.4.1, p.53).
func TestWrite_KeepsTheItemsType(t *testing.T) {
	b := New()
	defer b.Close() // the test is over before the simulator's first step
	for _, tc := range []struct {
		value xmlda.Value
		code  xmlda.ErrorCode
		want  int32
	}{
		{xmlda.NewString("42"), xmlda.ErrorCode{}, 42},
		{xmlda.NewFloat64(7), xmlda.ErrorCode{}, 7},
		{xmlda.NewString("5000"), xmlda.ErrorCode{}, 1000}, // clamped like an int
		{xmlda.NewString("forty"), xmlda.ErrBadType, 1000},
		{xmlda.NewNil(xmlda.NewInt32(0).TypeName()), xmlda.ErrBadType, 1000},
		{xmlda.NewInt64(1 << 40), xmlda.ErrRange, 1000},
	} {
		got := write(t, b, backend.WriteRequestItem{Ref: counter, Value: tc.value})
		v, err := read(t, b, counter).Value.Int32()
		if got.ResultID != tc.code || err != nil || v != tc.want {
			t.Errorf("Write of the %s %v: code %v, then the item is %d (%v); want %v and %d",
				tc.value.TypeName().Local, tc.value, got.ResultID, v, err, tc.code, tc.want)
		}
	}
}

// TestSimulator_GoesOnFromWhatWasWritten: within the range the item has, and
// with the quality of a new reading.
func TestSimulator_GoesOnFromWhatWasWritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New()
		defer b.Close()
		bad := xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0)
		write(t, b, backend.WriteRequestItem{Ref: counter, Value: xmlda.NewInt32(999)})
		// The value next to a quality that is not good is ignored.
		write(t, b, backend.WriteRequestItem{Ref: counter, Value: xmlda.NewInt32(5), Quality: &bad})
		for _, want := range []int32{1000, 0, 1} {
			time.Sleep(time.Second)
			synctest.Wait()
			s := read(t, b, counter)
			if v, err := s.Value.Int32(); err != nil || v != want || !s.Quality.IsGood() {
				t.Errorf("the counter is %d (%v) with the quality %q, want %d and good", v, err, s.Quality.QualityField(), want)
			}
		}
	})
}

// TestWatch_ASlowReaderLosesNoState: whoever falls behind gets the latest
// state, or a closed channel, after which the server polls.
func TestWatch_ASlowReaderLosesNoState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New()
		defer b.Close()
		ref := backend.ItemRef{ItemName: "Demo/Switch"}
		ch, err := b.WatchItems(t.Context(), []backend.WatchRequest{{Ref: ref}})
		if err != nil {
			t.Fatal(err)
		}
		for range 100 {
			write(t, b, backend.WriteRequestItem{Ref: ref, Value: xmlda.NewBool(false)})
		}
		write(t, b, backend.WriteRequestItem{Ref: ref, Value: xmlda.NewBool(true)})
		synctest.Wait()
		var last backend.ChangeEvent
		for {
			select {
			case ev, open := <-ch:
				if !open {
					return
				}
				last = ev
			default:
				if on, err := last.Sample.Value.Bool(); err != nil || !on {
					t.Errorf("the channel is open and its last event says %v, but the item is true", last.Sample.Value)
				}
				return
			}
		}
	})
}

// TestBrowse_ElementNameFilter_DAFormat: the format "identical to … DA 2.0, and
// DA 3.0" (§3.8.1, p.70).
func TestBrowse_ElementNameFilter_DAFormat(t *testing.T) {
	b := New()
	defer b.Close()
	b.addItem("Demo/Pump7", xmlda.NewBool(false), false, "")
	b.tree["Demo"] = append(b.tree["Demo"], "Pump7")
	for filter, want := range map[string][]string{
		"?emperature": {"Temperature"},
		"Pump#":       {"Pump7"},
		"[CS]*":       {"Counter", "Switch"},
		"[!CPMR]*":    {"Switch", "Temperature"},
		"[a-d]*":      {"Counter"},
		"*.*":         nil,
		"[^C]*":       {"Counter"}, // "^" is a character like any other
	} {
		res, err := b.Browse(context.Background(), backend.BrowseRequest{Ref: backend.ItemRef{ItemName: "Demo"}, ElementNameFilter: filter})
		var got []string
		for _, el := range res.Elements {
			got = append(got, el.Name)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %q (%v), want %q", filter, got, err, want)
		}
	}
	for _, filter := range []string{"[", "a[]", "[z-a]"} {
		_, err := b.Browse(context.Background(), backend.BrowseRequest{Ref: backend.ItemRef{ItemName: "Demo"}, ElementNameFilter: filter})
		var be *backend.Error
		if !errors.As(err, &be) || be.Code != xmlda.ErrInvalidFilter {
			t.Errorf("%q: %v, want E_INVALIDFILTER", filter, err)
		}
	}
}
