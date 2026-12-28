package backendtest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSuite_RestoresWhatItWrites: every check finds the writable item as it
// was before the first one, and so does whoever comes after the suite, also
// if a check fails.
func TestSuite_RestoresWhatItWrites(t *testing.T) {
	shortWaits(t)
	// The second one fails a check that writes.
	for _, flaw := range []string{"", "timestamp a year ahead"} {
		b := newLab(flaw)
		value := func() string {
			got, err := b.Read(context.Background(), []backend.ReadRequestItem{{Ref: backend.ItemRef{ItemName: "s"}}})
			if err != nil {
				t.Fatal(err)
			}
			return show(got[0].Value.Value) + " " + string(got[0].Value.Quality.QualityField())
		}
		before := value()
		runSuite(t, func() Fixture {
			if now := value(); now != before {
				t.Errorf("%q: a check starts with %s, the item was %s", flaw, now, before)
			}
			f := b.fixture()
			f.WritableItem, f.WriteValue = backend.ItemRef{ItemName: "s"}, xmlda.NewString("written by the kit")
			return f
		})
		if now := value(); now != before {
			t.Errorf("%q: after the suite the item is %s, it was %s", flaw, now, before)
		}
	}
}

// TestSuite_SaysWhatItCannotRestore: a backend that does not take back what
// the item had must not leave the suite passing.
func TestSuite_SaysWhatItCannotRestore(t *testing.T) {
	catches(t, "keeps another value when the item gets back what it had")
}

// TestSuite_RestoresTheTimestamp: an item whose timestamp can be written has
// afterwards the value, the quality and the time it had before.
func TestSuite_RestoresTheTimestamp(t *testing.T) {
	shortWaits(t)
	for name, apply := range map[string]time.Duration{"at once": 0, "applies writes late": 60 * time.Millisecond} {
		d := newDev()
		d.ts, d.apply = time.Unix(5000, 0), apply
		if apply > 0 {
			applyWait = 400 * time.Millisecond
		}
		accepts(t, name, func() Fixture {
			f := d.fix(xmlda.NewFloat64(2.5), false)
			f.Backend.Writer = qualified{d, ""}
			return f
		})
		time.Sleep(4 * apply)
		s, _ := d.get("w")
		if !s.Value.Equal(xmlda.NewFloat64(3)) || !s.Quality.IsGood() || !s.Timestamp.Equal(time.Unix(5000, 0)) {
			t.Errorf("%s: after the suite the item is %s, %q of %v, it was 3, good of %v",
				name, show(s.Value), s.Quality.QualityField(), s.Timestamp, time.Unix(5000, 0))
		}
	}
}

// TestSuite_NotesATimestampItCannotRestore: a backend that stamps writes
// itself, and refuses to be told a time, is not failed for that.
func TestSuite_NotesATimestampItCannotRestore(t *testing.T) {
	d := newDev()
	d.ts = time.Unix(5000, 0)
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		Run(t, func(*testing.T) Fixture { return d.fix(xmlda.NewFloat64(2.5), false) })
		return
	}
	out := output(t, "stamps itself")
	if !strings.Contains(out, "not the timestamp") || strings.Contains(out, "--- FAIL") {
		t.Errorf("want a NOTE about the timestamp and no failure:\n%s", out)
	}
}

// lastByTime keeps the writer that is last by time: a Write that is stamped
// earlier than the item is dropped, and no one is told.
type lastByTime struct {
	qualified
}

func (l lastByTime) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	if had, ok := l.get("w"); ok && items[0].Ref.ItemName == "w" && items[0].Timestamp != nil && items[0].Timestamp.Before(had.Timestamp) {
		return make([]backend.Result[backend.WriteOutcome], len(items)), nil
	}
	return l.qualified.Write(ctx, items)
}

// TestSuite_RestoresWhatDropsAnOlderTimestamp: the value is given back without
// the time it had then.
func TestSuite_RestoresWhatDropsAnOlderTimestamp(t *testing.T) {
	shortWaits(t)
	d := newDev()
	d.ts = time.Unix(5000, 0)
	accepts(t, "an older timestamp is dropped", func() Fixture {
		if s, _ := d.get("w"); !s.Value.Equal(xmlda.NewFloat64(3)) || !s.Quality.IsGood() {
			t.Errorf("a check starts with %s, %q; the item was 3, good", show(s.Value), s.Quality.QualityField())
		}
		f := d.fix(xmlda.NewFloat64(2.5), false)
		f.Backend.Writer = lastByTime{qualified{d, ""}}
		return f
	})
	if s, _ := d.get("w"); !s.Value.Equal(xmlda.NewFloat64(3)) || !s.Quality.IsGood() {
		t.Errorf("after the suite the item is %s, %q; it was 3, good", show(s.Value), s.Quality.QualityField())
	}
}
