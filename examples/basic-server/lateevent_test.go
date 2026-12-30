package main

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/examples/basic-server/memorybackend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/server"
)

// countingBackend is the example backend with its reads counted.
type countingBackend struct {
	*memorybackend.Backend
	reads atomic.Int32
}

func (b *countingBackend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	defer b.reads.Add(1)
	return b.Backend.Read(ctx, items)
}

// logLines is a writer that keeps what is logged.
type logLines struct {
	mu    sync.Mutex
	lines strings.Builder
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(p)
}

func (l *logLines) count(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.lines.String(), part)
}

// TestOldTimestampWrittenToASubscribedItem: the example backend takes the
// Timestamp a client writes, and pushes it. An old one makes an event that is
// older than what the subscriber already has: it is dropped, which is logged,
// and the value arrives with the read one sampling period later.
func TestOldTimestampWrittenToASubscribedItem(t *testing.T) {
	const rate = time.Second
	be := &countingBackend{Backend: memorybackend.New()}
	defer be.Close()
	log := &logLines{}
	h, err := server.New(server.Deps{
		Backend: backend.Backend{Status: be.Backend, Reader: be, Writer: be.Backend},
		Logger:  slog.New(slog.NewTextHandler(log, nil)),
	}, server.Config{})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			t.Errorf("Handler.Shutdown: %v", err)
		}
	}()
	ts := httptest.NewServer(h)
	defer ts.Close()

	// An item the backend does not change by itself.
	const name = "Demo/Message"
	body := strings.Replace(subscribeRequestBody(name, "CIH1"), `ClientItemHandle="CIH1"`,
		`ClientItemHandle="CIH1" RequestedSamplingRate="1000"`, 1)
	handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, ts.URL, body)).ServerSubHandle
	refresh := func() []wire.ItemValue {
		t.Helper()
		body := strings.Replace(polledRefreshRequestBody(handle, 0, false), "<ServerSubHandles>", `<Options ReturnItemTime="true"/><ServerSubHandles>`, 1)
		got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, ts.URL, body))
		var items []wire.ItemValue
		for _, list := range got.RItemList {
			items = append(items, list.Items...)
		}
		return items
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	// Subscribe's read, and the one after the watch has been set up.
	waitFor("the read after the watch", func() bool { return be.reads.Load() == 2 })
	time.Sleep(100 * time.Millisecond)
	if items := refresh(); len(items) != 0 {
		t.Fatalf("got %+v before anything was written", items)
	}

	old := time.Date(2000, 1, 2, 3, 4, 5, 0, time.UTC)
	write := strings.Replace(writeRequestBody(name, "string", "old news"), `<Items ItemName="`+name+`">`,
		`<Items ItemName="`+name+`" Timestamp="`+old.Format(time.RFC3339)+`">`, 1)
	written := time.Now()
	if got := decodeResponse[wire.WriteResponse](t, postSOAP(t, ts.URL, write)); len(got.RItemList.Items) != 1 || !got.RItemList.Items[0].ResultID.IsZero() {
		t.Fatalf("Write: %+v", got.RItemList.Items)
	}
	waitFor("the warning", func() bool { return log.count("a pushed event was dropped") == 1 })
	if items := refresh(); time.Since(written) < rate && len(items) != 0 {
		t.Fatalf("got %+v at once, want nothing of a dropped event", items)
	}

	var items []wire.ItemValue
	waitFor("the value", func() bool { items = refresh(); return len(items) != 0 })
	if took := time.Since(written); took < rate {
		t.Errorf("the value arrived after %v, want a sampling period", took)
	}
	if reads := be.reads.Load(); reads != 3 {
		t.Errorf("%d reads, want one more", reads)
	}
	if len(items) != 1 || items[0].Timestamp == nil || !items[0].Timestamp.Equal(old) {
		t.Fatalf("got %+v, want one value of %v", items, old)
	}
	if s, err := items[0].Value.StringValue(); err != nil || s != "old news" {
		t.Errorf("got value %q (%v), want the written one", s, err)
	}
	if items := refresh(); len(items) != 0 {
		t.Errorf("got %+v again", items)
	}
	if n := log.count("a pushed event was dropped"); n != 1 {
		t.Errorf("%d warnings", n)
	}
}
