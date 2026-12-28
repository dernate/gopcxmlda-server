package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestReadBack_ClientHangsUp: a client that goes away while the values it has
// written are read back is no error of this server, whatever the backend makes
// of the end of its context. One that failed or was too slow is.
func TestReadBack_ClientHangsUp(t *testing.T) {
	for name, tc := range map[string]struct {
		hangsUp bool
		err     error
		logged  bool
	}{
		"gone":                         {true, context.Canceled, false},
		"gone, error of the backend":   {true, errors.New("driver: interrupted"), false},
		"there, and the backend fails": {false, errors.New("driver: interrupted"), true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			be := backend.Backend{Status: newTestStatus(), Writer: echoWriter{},
				Reader: funcReader(func(context.Context, []backend.ReadRequestItem) (readResults, error) {
					if tc.hangsUp {
						cancel()
					}
					return nil, tc.err
				})}
			h := newTestHandler(t, be, Config{}, nil)
			log := &recordingLogger{}
			h.log = log
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(writeBody("true", "", writeItem("A", intValue)))).WithContext(ctx)
			req.Header.Set("Content-Type", "text/xml")
			h.ServeHTTP(httptest.NewRecorder(), req)
			lines := strings.Join(log.Lines(), "\n")
			if strings.Contains(lines, "ERROR") != tc.logged {
				t.Errorf("an error is logged: %v, want %v:\n%s", !tc.logged, tc.logged, lines)
			}
			if !strings.Contains(lines, "could not be read back") {
				t.Errorf("nothing says that the values are missing:\n%s", lines)
			}
		})
	}
}

// TestValidate_NamesWhatWasSet: of the two fields in the message about slots,
// a default is not what has to be changed.
func TestValidate_NamesWhatWasSet(t *testing.T) {
	err := Config{MaxConcurrentRequests: 1}.validate()
	if err == nil || !strings.Contains(err.Error(), "Config.MaxConcurrentRequests is 1") {
		t.Errorf("got %v, want a message that begins with the field that is set", err)
	}
}

type slowWatcher struct {
	backend.Reader
	onWatch func()
}

func (w slowWatcher) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	w.onWatch()
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestSubscribe_EndsDuringWatchItems: all items have been processed by then. A
// RequestDeadline that passes leaves a subscription that polls, of which the
// client gets the handle. If the client is gone, nothing is left.
func TestSubscribe_EndsDuringWatchItems(t *testing.T) {
	for name, gone := range map[string]bool{"RequestDeadline": false, "client gone": true} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			clk := clocktest.New(testEpoch)
			r := newTestReader()
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
			be := backend.Backend{Status: newTestStatus(), Reader: slowWatcher{r, func() {
				if gone {
					cancel()
				} else {
					clk.Advance(deadlineIn)
				}
			}}}
			h := newTestHandler(t, be, Config{}, clk)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
				opElement("Subscribe", `ReturnValuesOnReply="true"`, deadlineOptions(deadlineIn)+`<ItemList>`+writeItem("A", "")+`</ItemList>`))).WithContext(ctx)
			req.Header.Set("Content-Type", "text/xml")
			rec := &lossyWriter{ResponseRecorder: httptest.NewRecorder()}
			if gone { // its system answers the first data with a reset
				rec.flushes, rec.flushErr = 1, errors.New("connection reset")
			}
			start := time.Now()
			h.ServeHTTP(rec, req)
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("it took %v", took)
			}
			if gone {
				if n := h.subs.Count(); n != 0 {
					t.Errorf("%d subscriptions are left that nobody knows of", n)
				}
				return
			}
			got := decodeResponse[wire.SubscribeResponse](t, rec.Result())
			if got.ServerSubHandle == "" || h.subs.Count() != 1 || len(got.RItemList.Items) != 1 || got.RItemList.Items[0].ItemValue.Value == nil {
				t.Errorf("got %+v and %d subscriptions, want the handle and the value", got, h.subs.Count())
			}
		})
	}
}
