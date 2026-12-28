package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestReplies_HaveAContentLength: without it a reply is chunked in HTTP/1.1,
// and in HTTP/1.0 ends with the connection, which looks the same as a
// connection that broke. net/http adds it to small replies only, and not to
// those that are flushed.
func TestReplies_HaveAContentLength(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 100<<10)))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r, Writer: &testWriter{reader: r}, Browser: &testBrowser{},
		Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{{ItemName: "A"}: nil}}}, Config{ReapInterval: time.Hour}, nil)
	addr := serveTCP(t, h)
	handle := func(item string) string {
		return decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody(item, "c", true))).ServerSubHandle
	}
	for _, proto := range []string{"HTTP/1.0", "HTTP/1.1"} {
		for name, tc := range map[string]struct {
			body   string
			status int
		}{
			"GetStatus":            {getStatusRequestBody("c"), 200},
			"Browse":               {browseRequestBody(), 200},
			"GetProperties":        {getPropertiesRequestBody("A"), 200},
			"Read":                 {readRequestBody([]string{"A"}), 200},
			"Read, large":          {readRequestBody([]string{"Big"}), 200},
			"Write":                {writeRequestBody("A", "int", "1", true), 200},
			"Subscribe":            {subscribeRequestBody("A", "c", true), 200},
			"Subscribe, large":     {subscribeRequestBody("Big", "c", true), 200},
			"PolledRefresh":        {refreshBody("true", handle("A")), 200},
			"PolledRefresh, large": {refreshBody("true", handle("Big")), 200},
			"SubscriptionCancel":   {subscriptionCancelRequestBody(handle("A")), 200},
			"fault":                {refreshBody("true", "unknown"), 500},
			"fault, large":         {opElement("Nonsense"+strings.Repeat("x", 3000), "", ""), 500},
			"fault, SOAP 1.2":      {strings.ReplaceAll(opElement("Read", "", ""), "http://schemas.xmlsoap.org/soap/envelope/", "http://www.w3.org/2003/05/soap-envelope"), 500},
			"no XML":               {"nonsense", 500},
		} {
			t.Run(proto+"/"+name, func(t *testing.T) {
				c := dialTCP(t, addr)
				if _, err := fmt.Fprintf(c, "POST / %s\r\nHost: x\r\nContent-Type: text/xml\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s",
					proto, len(tc.body), tc.body); err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(c)
				if err != nil {
					t.Fatal(err)
				}
				_, sent, _ := bytes.Cut(raw, []byte("\r\n\r\n"))
				resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(sent)) || resp.TransferEncoding != nil {
					t.Errorf("Content-Length %q, Transfer-Encoding %v for %d bytes", got, resp.TransferEncoding, len(sent))
				}
				if resp.StatusCode != tc.status || !bytes.HasSuffix(bytes.TrimSpace(sent), []byte("Envelope>")) {
					t.Errorf("status %d, want %d with a whole envelope: %.300s", resp.StatusCode, tc.status, sent)
				}
			})
		}
	}
}

// completeWriter calls onComplete as soon as the client has as many bytes as
// Content-Length announced.
type completeWriter struct {
	*httptest.ResponseRecorder
	onComplete func()
}

func (w *completeWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if strconv.Itoa(w.Body.Len()) == w.Header().Get("Content-Length") {
		w.onComplete()
	}
	return n, err
}

// TestPolledRefresh_FreeOnceTheReplyIsComplete: a client may poll again, on
// another connection, as soon as it has the whole reply, whatever became of
// the call that sent it. It must not get E_BUSY for that.
func TestPolledRefresh_FreeOnceTheReplyIsComplete(t *testing.T) {
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 8000}, "A")
	for name, size := range map[string]int{"small": 1, "a fault, too large": 9000} {
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(strings.Repeat("v", size)))
		fake.Advance(time.Second)
		polled := 0
		w := &completeWriter{ResponseRecorder: httptest.NewRecorder(), onComplete: func() {
			polled++
			if f := decodeFault(t, postSOAP(t, h, refreshBody("false", handles[0]))); f != nil && f.Code.Local == "E_BUSY" {
				t.Errorf("%s: E_BUSY after the complete reply", name)
			}
		}}
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(refreshBody("false", handles[0])))
		h.ServeHTTP(w, req)
		if polled != 1 {
			t.Errorf("%s: the reply was complete %d times, want once", name, polled)
		}
	}
}

// TestDelivery_ClientThatCloses uses real connections, whose client closes
// its side in one way or another while the server builds the reply. net/http
// cancels the request's context in all three cases. In the first, though,
// the client is still there and reads. It is entitled to its reply, and must
// not find that it was given a handle that
// does not work, or get the same changes with every poll.
func TestDelivery_ClientThatCloses(t *testing.T) {
	for name, tc := range map[string]struct {
		close func(c *net.TCPConn) error
		reads bool
	}{
		"half": {func(c *net.TCPConn) error { return c.CloseWrite() }, true},
		"full": {func(c *net.TCPConn) error { return c.Close() }, false},
		"reset": {func(c *net.TCPConn) error {
			_ = c.SetLinger(0)
			return c.Close()
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			fake, r := clocktest.New(testEpoch), newTestReader()
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString("-"))
			log, metrics := &recordingLogger{}, newCauseMetrics()
			building, gone := make(chan struct{}), make(chan struct{})
			block := false
			h, err := New(Deps{Clock: fake, Logger: log, Metrics: metrics, Backend: backend.Backend{Status: newTestStatus(), Reader: r}},
				Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, ErrorText: func(c xmlda.ErrorCode, _ string) string {
					if block {
						building <- struct{}{}
						<-gone
					}
					return c.Local
				}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
			ended := make(chan struct{}, 1)
			cancelled := make(chan struct{}, 1)
			addr := serveTCP(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Done of the request's own context is closed before the
				// contexts derived from it are cancelled, and it is one of
				// those that the Handler looks at. When cancel returns, all
				// of them are.
				ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
				defer cancel()
				context.AfterFunc(r.Context(), func() {
					cancel()
					cancelled <- struct{}{}
				})
				h.ServeHTTP(w, r.WithContext(ctx))
				ended <- struct{}{}
			}))
			// exchange returns the reply, or "" if the client did not read.
			exchange := func(body string) string {
				block = true
				c := dialTCP(t, addr)
				sendHTTP(t, c, body)
				<-building
				if err := tc.close(c); err != nil {
					t.Fatal(err)
				}
				<-cancelled
				gone <- struct{}{}
				raw := ""
				if tc.reads {
					resp, err := http.ReadResponse(bufio.NewReader(c), nil)
					if err != nil {
						t.Fatal(err)
					}
					raw = readBody(t, resp)
				}
				<-ended
				block = false
				return raw
			}

			raw := exchange(opElement("Subscribe", `ReturnValuesOnReply="true"`,
				`<ItemList EnableBuffering="true"><Items ItemName="A"/><Items ItemName="unknown"/></ItemList>`))
			if !tc.reads {
				if n := h.subs.Count(); n != 0 {
					t.Errorf("%d subscriptions exist that no client knows of", n)
				}
				checkUndeliveredReport(t, log, metrics, "subscribe_not_delivered", "INFO a new subscription was cancelled")
				raw = readBody(t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`,
					`<ItemList EnableBuffering="true"><Items ItemName="A"/></ItemList>`)))
			}
			handle := decodeResponseFrom[wire.SubscribeResponse](t, raw).ServerSubHandle
			if got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle))); len(got.InvalidServerSubHandles) != 0 {
				t.Fatalf("the client was given a handle that does not work: %+v", got)
			}

			metrics.subs, log.lines = nil, nil
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString("a"))
			fake.Advance(time.Second)
			raw = exchange(refreshBody("false", handle, "gone"))
			next := texts(t, decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handle))))
			if tc.reads {
				if s := texts(t, decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)); s != "a" || next != "" {
					t.Errorf("the client got %q and then %q, want the change once", s, next)
				}
				if got := metrics.subscriptionErrors(); len(got) != 0 {
					t.Errorf("delivered replies were counted as %v", got)
				}
				return
			}
			if next != "a" {
				t.Errorf("the next refresh returned %q, want the change that was not delivered", next)
			}
			checkUndeliveredReport(t, log, metrics, "refresh_not_delivered", "INFO a refresh was not delivered")
		})
	}
}

// TestPolledRefresh_BackToBackOverTwoConnections polls again on another
// connection the moment the reply is there. (20,000 refreshes gave 172
// E_BUSY with a Content-Length on a reply sent in one piece.)
func TestPolledRefresh_BackToBackOverTwoConnections(t *testing.T) {
	n := 2000
	if s := os.Getenv("SERVER_BACK_TO_BACK_REFRESHES"); s != "" {
		n, _ = strconv.Atoi(s)
	}
	h, _, _, handles := undeliveredSetup(t, Config{}, "A")
	addr := serveTCP(t, h)
	body := refreshBody("false", handles[0])
	var readers [2]*bufio.Reader
	var conns [2]net.Conn
	for i := range conns {
		conns[i] = dialTCP(t, addr)
		readers[i] = bufio.NewReader(conns[i])
	}
	busy := 0
	for i := range n {
		sendHTTP(t, conns[i%2], body)
		resp, err := http.ReadResponse(readers[i%2], nil)
		if err != nil {
			t.Fatal(err)
		}
		if raw := readBody(t, resp); strings.Contains(raw, "E_BUSY") {
			busy++
		} else if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, raw)
		}
	}
	if busy != 0 {
		t.Errorf("%d of %d refreshes got E_BUSY after the previous reply was complete", busy, n)
	}
}

// TestPolledRefresh_ReductionKeepsWhatFits: 20 changes of 3 KB and 20 tiny
// ones do not fit into 60,000 bytes. The reply was 4,305 bytes, with the
// latest value of each subscription only.
func TestPolledRefresh_ReductionKeepsWhatFits(t *testing.T) {
	const limit = 60_000
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: limit}, "Large", "Small")
	for i := range 20 {
		letter := string(rune('a' + i))
		r.Set(backend.ItemRef{ItemName: "Large"}, xmlda.NewString(letter+strings.Repeat("v", 3000)))
		r.Set(backend.ItemRef{ItemName: "Small"}, xmlda.NewString(letter))
		fake.Advance(time.Second)
	}
	raw := readBody(t, postSOAP(t, h, refreshBody("false", handles...)))
	if len(raw) > limit || len(raw) < limit-3500 {
		t.Errorf("the reply has %d bytes: it should use the limit of %d but for less than one change", len(raw), limit)
	}
	got := decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
	s := texts(t, got)
	large, small, _ := strings.Cut(s, "t")
	if small != "abcdefghijklmnopqrst" {
		t.Errorf("the small subscription lost changes: %q", small)
	}
	if !strings.HasPrefix(large, "!") || !strings.HasSuffix("abcdefghijklmnopqrs", large[1:]) || !got.DataBufferOverflow {
		t.Errorf("large subscription: %q (overflow %v), want its latest changes, marked", large, got.DataBufferOverflow)
	}
}

// TestAnswerFetch_ReleasesTheLockFirst: whoever waits for the status may
// look at Stats as soon as it has the answer.
func TestAnswerFetch_ReleasesTheLockFirst(t *testing.T) {
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Config{}, nil)
	h.statusLock <- struct{}{}
	done := make(chan statusFetch) // nobody receives yet
	go h.answerFetch(done, statusFetch{})
	select {
	case h.statusLock <- struct{}{}:
		<-h.statusLock
	case <-time.After(10 * time.Second):
		t.Error("the lock is still held while the answer is being sent")
	}
	<-done
}

// TestPolledRefresh_FaultKeepsTheSubscription: a client whose refreshes are
// refused for their size is still there, and has been told what to do. This is
// the one case left for a fault: ReturnAllItems with more items than there is
// room for even without their values.
func TestPolledRefresh_FaultKeepsTheSubscription(t *testing.T) {
	fake, r := clocktest.New(testEpoch), newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString("a"))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
		Config{ReapInterval: time.Second, ReapGraceMultiplier: 1, MaxResponseBytes: 4000}, fake)
	handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe",
		`ReturnValuesOnReply="false" SubscriptionPingRate="5000"`, `<ItemList>`+strings.Repeat(`<Items ItemName="A"/>`, 200)+`</ItemList>`))).ServerSubHandle
	for range 5 {
		for range 3 {
			fake.Advance(time.Second)
		}
		if f := decodeFault(t, postSOAP(t, h, refreshBody("true", handle))); f == nil || f.Code.Local != "E_OUTOFMEMORY" ||
			!strings.Contains(f.Text, "larger than the 4000 bytes") || !strings.Contains(f.Text, "fewer ServerSubHandles") {
			t.Fatalf("got %+v, want an E_OUTOFMEMORY that says what to do", f)
		}
	}
	// None of the values got lost by that.
	n := 0
	for range 200 {
		n += strings.Count(outline(t, readBody(t, postSOAP(t, h, refreshBody("false", handle)))), "a")
	}
	if n != 200 {
		t.Errorf("%d values delivered afterwards, want 200", n)
	}
}

// TestPolledRefresh_ReductionTriesTwice: the first attempt relies on an
// estimate, which is wrong here because Config.ErrorText has become talkative
// in the meantime. The latest value of each item still fits.
func TestPolledRefresh_ReductionTriesTwice(t *testing.T) {
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 60_000}, "A")
	for i := range 30 {
		r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(string(rune('a'+i%26))+strings.Repeat("v", 3000)))
		fake.Advance(time.Second)
	}
	calls := 0
	h.cfg.ErrorText = func(xmlda.ErrorCode, string) string {
		if calls++; calls == 1 {
			return "short"
		}
		return strings.Repeat("t", 10_000)
	}
	got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handles...)))
	if s := texts(t, got); s != "!d" || !got.DataBufferOverflow { // the 30th
		t.Errorf("got %q (overflow %v), want the latest value only", s, got.DataBufferOverflow)
	}
}

// TestDelivery_WaitsForTheReset: a client that is gone says so only in answer
// to the first data, one round trip later. Sending the rest at once would
// find the connection in order, and the changes would be lost.
func TestDelivery_WaitsForTheReset(t *testing.T) {
	h, r, fake, handles := undeliveredSetup(t, Config{}, "A")
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString("a"))
	fake.Advance(time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.cfg.RequiresFault = func(string, xmlda.ServerState) (bool, xmlda.ErrorCode) {
		cancel() // net/http does when the client closes
		return false, xmlda.ErrorCode{}
	}
	w := &resetWriter{ResponseRecorder: httptest.NewRecorder(), roundTrip: resetWait / 5}
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(refreshBody("false", handles[0]))).WithContext(ctx))
	h.cfg.RequiresFault = DefaultRequiresFault
	got := decodeResponse[wire.SubscriptionPolledRefreshResponse](t, postSOAP(t, h, refreshBody("false", handles[0])))
	if s := texts(t, got); s != "a" {
		t.Errorf("the next refresh has %q, want the change that was not delivered", s)
	}
}

// resetWriter is a connection whose peer has gone: writes fail from a round
// trip after the first one on.
type resetWriter struct {
	*httptest.ResponseRecorder
	roundTrip time.Duration
	first     time.Time
}

func (w *resetWriter) Write(p []byte) (int, error) {
	if w.first.IsZero() {
		w.first = time.Now()
	} else if time.Since(w.first) >= w.roundTrip {
		return 0, errors.New("connection reset by peer")
	}
	return w.ResponseRecorder.Write(p)
}

func (w *resetWriter) FlushError() error { return nil }
