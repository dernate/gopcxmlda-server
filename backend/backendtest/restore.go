package backendtest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// restoreAfter reads Fixture.WritableItem before a check writes to it, and
// returns what puts it back, which is to be done whether the check passes or
// fails, and looks by reading that it worked.
func restoreAfter(t *testing.T, f Fixture) (restore func(accepted []backend.WriteRequestItem)) {
	t.Helper()
	ref := f.WritableItem
	if f.Backend.Writer == nil || f.Backend.Reader == nil || ref == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		return func([]backend.WriteRequestItem) {}
	}
	had, ok := readOne(f, ref)
	if !ok || had.Value.IsNil() {
		return func([]backend.WriteRequestItem) {
			t.Helper()
			t.Log("NOTE: Fixture.WritableItem had no value that could be read before the Write, so it is NOT restored")
		}
	}
	// A value that moves by itself cannot be verified.
	again, ok := readOne(f, ref)
	moves := ok && !again.Value.Equal(had.Value)
	return func(accepted []backend.WriteRequestItem) {
		t.Helper()
		done := false
		// Also if a call does not return or panics, which ends this.
		defer func() {
			if !done {
				t.Errorf("%+v was NOT restored, or that could not be checked: a call did not return or panicked. It had %s before "+
					"the Write; check it, and set it back by hand.", ref, show(had.Value))
			}
		}()
		var now backend.ItemSample
		// settles reports whether the item reads as ok says for half of
		// applyWait without a break: a device may apply a write late, and
		// until then the item still has what it had before.
		settles := func(ok func(backend.ItemSample) bool) bool {
			t.Helper()
			var since time.Time
			for end := time.Now().Add(2 * applyWait); ; time.Sleep(applyWait / 100) {
				var readable bool
				now, readable = readOne(f, ref)
				switch {
				case !readable || !ok(now):
					since = time.Time{}
					if time.Now().After(end) {
						return false
					}
				case since.IsZero():
					since = time.Now()
				case time.Since(since) >= applyWait/2:
					return true
				}
			}
		}
		value := func(s backend.ItemSample) bool { return s.Value.Equal(had.Value) }
		both := func(s backend.ItemSample) bool {
			return value(s) && s.Quality.QualityField() == had.Quality.QualityField()
		}
		// Why the item would not take what it had.
		var refused string
		write := func(item backend.WriteRequestItem) {
			t.Helper()
			got, err := f.Backend.Writer.Write(context.Background(), []backend.WriteRequestItem{item})
			switch {
			case err != nil:
				refused = err.Error()
			case len(got) == 1 && got[0].ResultID.IsError():
				refused = got[0].ResultID.Local
			case len(got) == 1 && got[0].Value.Clamped:
				refused = "clamped"
			default:
				refused = ""
			}
		}
		// A device may apply a write late. If something else than the item had
		// was accepted and is not there yet, it is waited for, so that it
		// cannot arrive after what is written back.
		onItsWay := slices.ContainsFunc(accepted, func(w backend.WriteRequestItem) bool {
			v, err := w.Value.ConvertTo(had.Value.Type())
			return w.Ref == ref && !(err == nil && v.Equal(had.Value))
		})
		for end := time.Now().Add(2 * applyWait); onItsWay && time.Now().Before(end); time.Sleep(applyWait / 100) {
			s, readable := readOne(f, ref)
			onItsWay = readable && value(s)
		}
		// Written back whether the item looks changed or not: value and time
		// first, then the quality, since a Write of a quality that is not good
		// need not take the value. Each is judged by reading the item. What a
		// Write with the time did not achieve is written again without it,
		// except to an item that changes by itself, where that cannot be seen.
		var stamp *time.Time
		if !had.Timestamp.IsZero() {
			stamp = &had.Timestamp
		}
		write(backend.WriteRequestItem{Ref: ref, Value: had.Value, Timestamp: stamp})
		if refused != "" && stamp != nil {
			// A backend that cannot write a timestamp refuses it as a whole.
			write(backend.WriteRequestItem{Ref: ref, Value: had.Value})
		}
		var restored, changes, said bool
		changes = moves
		if refused == "" {
			restored = settles(value)
			if !restored && !changes && now.Value.IsValid() {
				changes = movesByItself(t, f, ref, now.Value, "that it was restored")
				said = changes
			}
			// A backend may drop a Write that is stamped earlier than the item,
			// and report success.
			if !restored && !changes && stamp != nil {
				write(backend.WriteRequestItem{Ref: ref, Value: had.Value})
				if refused == "" {
					restored = settles(value)
				}
			}
		} else {
			// Nothing to wait for.
			var readable bool
			now, readable = readOne(f, ref)
			restored = readable && value(now)
		}
		quality := func(s backend.ItemSample) bool { return s.Quality.QualityField() == had.Quality.QualityField() }
		if (restored || changes) && !quality(now) {
			taken := both
			if changes {
				taken = quality
			}
			timed := stamp != nil && now.Timestamp.Equal(*stamp)
			// A backend that cannot write a quality refuses this as a whole.
			write(backend.WriteRequestItem{Ref: ref, Value: had.Value, Quality: &had.Quality, Timestamp: stamp})
			if (refused != "" || !settles(taken)) && !changes && stamp != nil {
				write(backend.WriteRequestItem{Ref: ref, Value: had.Value, Quality: &had.Quality})
				if (refused != "" || !settles(both)) && timed && !now.Timestamp.Equal(*stamp) {
					// The quality is not to be had; the time was.
					write(backend.WriteRequestItem{Ref: ref, Value: had.Value, Timestamp: stamp})
					settles(value)
				}
			}
		}
		switch {
		case restored && both(now) && !changes && stamp != nil && !now.Timestamp.Equal(*stamp):
			t.Logf("NOTE: Fixture.WritableItem has its value and quality again, but not the timestamp %s: after being "+
				"written back it has %s.", stamp.Format(time.RFC3339Nano), now.Timestamp.Format(time.RFC3339Nano))
		case restored && both(now):
		case changes:
			if !said {
				t.Logf("NOTE: %+v changes by itself, so it could not be checked that it was restored", ref)
			}
		case restored:
			t.Logf("NOTE: Fixture.WritableItem has its value again, but the quality %q instead of %q",
				now.Quality.QualityField(), had.Quality.QualityField())
		case now.Value.IsValid() && movesByItself(t, f, ref, now.Value, "that it was restored"):
		case refused != "":
			// Not every value an item starts with can be written to it.
			t.Logf("NOTE: Fixture.WritableItem could not be restored: before the Write it was %s, now it is %s, and the "+
				"Write of the former is answered %q. Set it back by hand, or give the item a value that can be written "+
				"before the suite runs.", show(had.Value), show(now.Value), refused)
		default:
			t.Errorf("Fixture.WritableItem could NOT be restored: before the Write it was %s, now it is %s (the Write "+
				"back succeeded). Set it back by hand.", show(had.Value), show(now.Value))
		}
		done = true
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
