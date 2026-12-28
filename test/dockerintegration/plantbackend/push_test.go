package plantbackend

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestWatchItems_SendsWhatReadGives: for the simulator's changes and for
// writes, the same outcome as a Read, E_WRITEONLY included.
func TestWatchItems_SendsWhatReadGives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New()
		defer b.Close()
		notifier, ok := any(b).(backend.ChangeNotifier)
		if !ok {
			t.Fatal("the backend offers no push")
		}
		ticking := backend.ItemRef{ItemName: "Plant/BuildingB/Tank1/Level"}
		writeOnly := backend.ItemRef{ItemName: "Plant/BuildingB/Tank1/ResetCode"}
		ch, err := notifier.WatchItems(t.Context(), []backend.WatchRequest{{Ref: ticking}, {Ref: writeOnly}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Write(context.Background(), []backend.WriteRequestItem{{Ref: writeOnly, Value: xmlda.NewInt32(1)}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		seen := map[backend.ItemRef]bool{}
		for len(ch) > 0 {
			ev := <-ch
			read, err := b.Read(context.Background(), []backend.ReadRequestItem{{Ref: ev.Ref}})
			if err != nil {
				t.Fatal(err)
			}
			if ev.ResultID != read[0].ResultID || !ev.Sample.Value.Equal(read[0].Value.Value) {
				t.Errorf("%v: event %v %v, Read %v %v", ev.Ref, ev.ResultID.Local, ev.Sample.Value, read[0].ResultID.Local, read[0].Value.Value)
			}
			seen[ev.Ref] = true
		}
		if !seen[ticking] || !seen[writeOnly] {
			t.Errorf("events for %v only", seen)
		}
	})
}
