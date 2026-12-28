package backendtest

import (
	"context"
	"testing"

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
