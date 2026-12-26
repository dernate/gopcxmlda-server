package server

import (
	"bufio"
	"bytes"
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
		return decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, subscribeRequestBody(item, "c", true))).ServerSubHandle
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
	got := decodeResponseFrom[xmlda.SubscriptionPolledRefreshResponse](t, raw)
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
