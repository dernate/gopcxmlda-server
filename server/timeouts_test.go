package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// These tests use real TCP connections: deadlines exist only there, and a
// peer that does not read is only noticeable once socket buffers are full.

// serveTCP mounts h in a plain http.Server without any timeout of its
// own, the way an embedding application might.
func serveTCP(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h} // no timeouts, on purpose
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func dialTCP(t *testing.T, addr string) *net.TCPConn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c.(*net.TCPConn)
}

func sendHTTP(t *testing.T, c net.Conn, body string) {
	t.Helper()
	if _, err := fmt.Fprintf(c, "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: text/xml\r\nContent-Length: %d\r\n\r\n%s",
		len(body), body); err != nil {
		t.Fatal(err)
	}
}

// eventually is how long these tests wait for something that must happen.
// It only bounds a failing run, so it is generous: on a loaded machine
// under the race detector, encoding a large reply alone takes seconds.
const eventually = 2 * time.Minute

func waitFor(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not within %v: %s", within, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// rendezvousReader answers no Read before as many have arrived as waiting
// was set to.
type rendezvousReader struct {
	backend.Reader
	waiting sync.WaitGroup
}

func (r *rendezvousReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.waiting.Done()
	r.waiting.Wait()
	return r.Reader.Read(ctx, items)
}

// TestSlowReader_ReleasesItsSlot: a client that sends a request and never
// reads the answer held its slot for as long as it stayed connected, so
// MaxConcurrentRequests such clients shut everybody else out for good.
func TestSlowReader_ReleasesItsSlot(t *testing.T) {
	// Seeing both slots taken by polling Stats is a race: on a loaded
	// machine the first can be released before the second is taken. The
	// backend therefore answers only once both requests have reached it.
	const slots = 2
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 12<<20))) // beyond any socket buffer
	both := &rendezvousReader{Reader: r}
	both.waiting.Add(slots)
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: both},
		Config{MaxConcurrentRequests: slots, RequestTimeout: eventually, ResponseWriteTimeout: time.Second}, nil) // the client after them has to get through within it
	addr := serveTCP(t, h)

	for range slots {
		c := dialTCP(t, addr)
		_ = c.SetReadBuffer(4096)
		sendHTTP(t, c, readRequestBody([]string{"Big"}))
	}
	both.waiting.Wait()
	waitFor(t, "the slots of clients that never read are released", eventually,
		func() bool { return h.Stats().InFlightRequests == 0 })

	resp, err := postSOAPRealAsync(http.DefaultClient, addr, getStatusRequestBody("c"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("another client got status %d, want 200", resp.StatusCode)
	}
}

// TestSlowBody_ReleasesItsSlot: the same with a request body that keeps
// arriving, one byte at a time, without ever completing.
func TestSlowBody_ReleasesItsSlot(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(),
		Config{MaxConcurrentRequests: 1, MaxConcurrentPolledRefresh: -1, BodyReadTimeout: 300 * time.Millisecond}, nil)
	addr := serveTCP(t, h)
	c := dialTCP(t, addr)
	if _, err := io.WriteString(c, "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: text/xml\r\nTransfer-Encoding: chunked\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				if _, err := io.WriteString(c, "1\r\n \r\n"); err != nil {
					return
				}
			}
		}
	}()

	// The body is only read by a request that holds a slot, so this answer
	// shows that it did.
	_ = c.SetReadDeadline(time.Now().Add(eventually))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("the slow client got no answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Errorf("status %d, want 408", resp.StatusCode)
	}
	waitFor(t, "the slot is released", eventually, func() bool { return h.Stats().InFlightRequests == 0 })
}

// TestTimeouts_LeaveLongPollAlone: the wait of a SubscriptionPolledRefresh
// is legitimate and far longer than either deadline. Both the reply to it
// and the connection afterwards must be intact.
func TestTimeouts_LeaveLongPollAlone(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
		// Every exchange below has to get through within these, on a loaded
		// machine too.
		Config{BodyReadTimeout: time.Second, ResponseWriteTimeout: time.Second}, nil)
	addr := serveTCP(t, h)
	c := dialTCP(t, addr)
	br := bufio.NewReader(c)
	exchange := func(body string) string {
		t.Helper()
		sendHTTP(t, c, body)
		_ = c.SetReadDeadline(time.Now().Add(eventually))
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("on the one keep-alive connection: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, raw)
		}
		return raw
	}

	handle := decodeResponseFrom[wire.SubscribeResponse](t, exchange(subscribeRequestBody("A", "h", true))).ServerSubHandle
	const wait = 2500 * time.Millisecond
	start := time.Now()
	hold := start.UTC().Format(time.RFC3339Nano) // a wait needs a HoldTime, here one that is over
	exchange(polledRefreshRequestBody(handle, hold, int(wait/time.Millisecond), false))
	if took := time.Since(start); took < wait {
		t.Errorf("the long poll returned after %v, want the full %v", took, wait)
	}
	// Idle for longer than both deadlines, then use the connection again:
	// neither deadline may outlive the request it was set for.
	time.Sleep(1500 * time.Millisecond)
	exchange(getStatusRequestBody("c"))
}

// TestSlowButReadingClient_GetsItsWholeReply: ResponseWriteTimeout is about
// a peer that does not read. One that reads steadily, only slower than the
// reply's size over that timeout, was cut off in the middle.
func TestSlowButReadingClient_GetsItsWholeReply(t *testing.T) {
	const size = 16 << 20
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", size)))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
		Config{ResponseWriteTimeout: time.Second}, nil)
	c := dialTCP(t, serveTCP(t, h))
	_ = c.SetReadBuffer(64 << 10)
	sendHTTP(t, c, readRequestBody([]string{"Big"}))

	_ = c.SetReadDeadline(time.Now().Add(eventually))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	start, got := time.Now(), int64(0)
	for {
		n, err := io.CopyN(io.Discard, resp.Body, 512<<10)
		got += n
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("cut off after %d bytes and %v: %v", got, time.Since(start), err)
		}
		// About 8 MB/s: two seconds in all, twice the timeout, and a pause
		// that leaves a loaded machine more than 900 ms before the client
		// counts as one that takes nothing.
		time.Sleep(60 * time.Millisecond)
	}
	if got < size {
		t.Errorf("got %d bytes, want the whole reply of more than %d", got, size)
	}
}

// TestCutReply_IsLoggedAndCounted: a reply the client did not take is
// otherwise invisible to the operator.
func TestCutReply_IsLoggedAndCounted(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 12<<20)))
	log, metrics := &recordingLogger{}, newCauseMetrics()
	h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}, Logger: log, Metrics: metrics},
		Config{ResponseWriteTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	c := dialTCP(t, serveTCP(t, h))
	_ = c.SetReadBuffer(4096)
	sendHTTP(t, c, readRequestBody([]string{"Big"}))

	waitFor(t, "the cut reply is counted", eventually, func() bool { return metrics.count("Read:response_not_sent") == 1 })
	waitFor(t, "the request ends", eventually, func() bool { return h.Stats().InFlightRequests == 0 })
	lines := log.Lines()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "WARN the response could not be sent completely operation Read") {
		t.Errorf("log %q, want one warning about the cut reply", lines)
	}
}

// deadlineRecorder is a ResponseWriter that accepts deadlines, and takes
// some time for each write.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	perWrite  time.Duration
	deadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	r.deadlines = append(r.deadlines, t)
	return nil
}

func (r *deadlineRecorder) Write(p []byte) (int, error) {
	time.Sleep(r.perWrite)
	return r.ResponseRecorder.Write(p)
}

// TestDeadlineWriter_Budget: progress extends the deadline, but only up to
// the budget the reply's size earns. A peer that takes just enough to never
// stall must not hold its slot for as long as it likes.
func TestDeadlineWriter_Budget(t *testing.T) {
	const chunks = 20
	const timeout = 40 * time.Millisecond
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), perWrite: 5 * time.Millisecond}
	// A rate at which the whole reply earns another 20 ms.
	w := &deadlineWriter{ResponseWriter: rec, timeout: timeout, minRate: chunks * writeChunk * 50}
	start := time.Now()
	body := strings.Repeat("x", chunks*writeChunk)
	if n, err := io.WriteString(w, body); n != len(body) || err != nil {
		t.Fatalf("wrote %d, %v", n, err)
	}
	first, last := rec.deadlines[0], rec.deadlines[len(rec.deadlines)-1]
	if !last.After(first) {
		t.Error("progress did not extend the deadline")
	}
	// The budget starts after start, by whatever the scheduler needed.
	if budget := first.Add(20 * time.Millisecond); last.After(budget) {
		t.Errorf("the last deadline is %v after the start, beyond the budget of %v", last.Sub(start), budget.Sub(start))
	}
	if rec.Body.String() != body {
		t.Error("the reply was altered")
	}
}

func TestConfig_ConnectionTimeoutDefaults(t *testing.T) {
	d := Config{}.WithDefaults()
	if d.BodyReadTimeout != 30*time.Second || d.ResponseWriteTimeout != 30*time.Second {
		t.Errorf("defaults: BodyReadTimeout=%v ResponseWriteTimeout=%v", d.BodyReadTimeout, d.ResponseWriteTimeout)
	}
	n := Config{BodyReadTimeout: -1, ResponseWriteTimeout: -1}.WithDefaults()
	if n.BodyReadTimeout >= 0 || n.ResponseWriteTimeout >= 0 {
		t.Error("a negative value must survive WithDefaults as \"no deadline\"")
	}
}

// TestRejectedMethod_DoesNotWaitForTheBody: net/http reads what is left of
// a body before it finishes an early answer, so the deadline has to be set
// even for a request that is rejected at once.
func TestRejectedMethod_DoesNotWaitForTheBody(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{BodyReadTimeout: 300 * time.Millisecond}, nil)
	c := dialTCP(t, serveTCP(t, h))
	if _, err := io.WriteString(c, "PUT / HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer while the body is incomplete: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("status %d, want 405", resp.StatusCode)
	}
}
