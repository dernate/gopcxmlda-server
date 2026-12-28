package backendtest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// restoreAfter reads Fixture.WritableItem before a check, and returns what
// puts it back if the check has written to it. It does that whether the check
// passes or fails, and looks by reading that it worked.
func restoreAfter(t *testing.T, f Fixture) (restore func()) {
	t.Helper()
	ref := f.WritableItem
	if f.Backend.Writer == nil || f.Backend.Reader == nil || ref == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		return func() {}
	}
	had, ok := readOne(f, ref)
	if !ok || had.Value.IsNil() {
		return func() {
			t.Helper()
			t.Log("NOTE: Fixture.WritableItem had no value that could be read before the Write, so it is NOT restored")
		}
	}
	// A value that moves by itself cannot be verified.
	again, ok := readOne(f, ref)
	moves := ok && !again.Value.Equal(had.Value)
	return func() {
		t.Helper()
		var now backend.ItemSample
		same := func() bool {
			var ok bool
			now, ok = readOne(f, ref)
			return ok && now.Value.Equal(had.Value) && now.Quality.QualityField() == had.Quality.QualityField()
		}
		if same() {
			return
		}
		var refused string
		write := func(item backend.WriteRequestItem) {
			t.Helper()
			got, err := f.Backend.Writer.Write(context.Background(), []backend.WriteRequestItem{item})
			switch {
			case err != nil:
				refused = err.Error()
			case len(got) == 1 && got[0].ResultID.IsError():
				refused = got[0].ResultID.Local
			default:
				refused = ""
			}
		}
		write(backend.WriteRequestItem{Ref: ref, Value: had.Value})
		if !same() && now.Quality.QualityField() != had.Quality.QualityField() {
			// A backend that cannot write a quality refuses this as a whole.
			write(backend.WriteRequestItem{Ref: ref, Value: had.Value, Quality: &had.Quality, Timestamp: &had.Timestamp})
		}
		// A device may take a moment.
		for end := time.Now().Add(applyWait); !same() && time.Now().Before(end); {
			time.Sleep(applyWait / 100)
		}
		switch {
		case same() || moves:
		case now.Value.IsValid() && now.Value.Equal(had.Value):
			t.Logf("NOTE: Fixture.WritableItem has its value again, but the quality %q instead of %q",
				now.Quality.QualityField(), had.Quality.QualityField())
		default:
			t.Errorf("Fixture.WritableItem could NOT be restored: before the Write it was %s, now it is %s (the Write "+
				"back answered %q). Set it back by hand.", show(had.Value), show(now.Value), refused)
		}
	}
}

// show writes out v for a message.
func show(v xmlda.Value) string {
	if s, err := v.ConvertTo(xmlda.TypeString); err == nil {
		if text, err := s.StringValue(); err == nil {
			return fmt.Sprintf("%q", text)
		}
	}
	if !v.IsValid() {
		return "unknown"
	}
	return "another value of the type " + v.TypeName().Local
}
