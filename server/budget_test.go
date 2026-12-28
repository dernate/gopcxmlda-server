package server

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// stalledWriter is a client that takes nothing of its reply until released.
type stalledWriter struct {
	*httptest.ResponseRecorder
	writing chan struct{} // closed when the reply is about to be sent
	once    sync.Once
	release chan struct{}
}

func (w *stalledWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.writing) })
	<-w.release
	return w.ResponseRecorder.Write(p)
}

func soapPost(body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", body)
	r.Header.Set("Content-Type", "text/xml")
	return r
}

// budgetHandler has room for two of its "Big" replies, not for three.
func budgetHandler(t *testing.T) (*Handler, *causeMetrics, *recordingLogger) {
	t.Helper()
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 1<<20)))
	r.Set(backend.ItemRef{ItemName: "Small"}, xmlda.NewInt32(1))
	metrics, log := newCauseMetrics(), &recordingLogger{}
	h, err := New(Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}, Metrics: metrics, Logger: log},
		Config{MaxRequestBodyBytes: 256 << 10, MaxResponseBytes: 2 << 20, MaxBufferedBytes: 3 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginShutdown)
	return h, metrics, log
}

func wantOverload(t *testing.T, resp *http.Response) {
	t.Helper()
	if f := decodeFault(t, resp); resp.StatusCode != http.StatusInternalServerError || f == nil || f.Code.Local != "E_OUTOFMEMORY" {
		t.Errorf("status %d, fault %v, want E_OUTOFMEMORY", resp.StatusCode, f)
	}
}

// TestMemoryBudget_Responses: each reply is within MaxResponseBytes, and
// nothing used to limit how many of them wait in memory for their clients.
func TestMemoryBudget_Responses(t *testing.T) {
	h, metrics, log := budgetHandler(t)
	big := readRequestBody([]string{"Big"})
	release := make(chan struct{})
	var wg sync.WaitGroup
	var stalled []*stalledWriter
	for range 2 {
		w := &stalledWriter{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), release: release}
		stalled = append(stalled, w)
		wg.Go(func() { h.ServeHTTP(w, soapPost(strings.NewReader(big))) })
		<-w.writing
	}

	wantOverload(t, postSOAP(t, h, big))
	if metrics.count("Read:memory_budget") != 1 || !strings.Contains(strings.Join(log.Lines(), "\n"), "Config.MaxBufferedBytes") {
		t.Errorf("not reported: %v %v", metrics.causes, log.Lines())
	}
	for _, body := range []string{getStatusRequestBody("c"), readRequestBody([]string{"Small"})} {
		if resp := postSOAP(t, h, body); resp.StatusCode != http.StatusOK {
			t.Errorf("a small request got status %d beside large ones", resp.StatusCode)
		}
	}

	close(release)
	wg.Wait()
	for _, w := range stalled {
		if v := decodeResponse[wire.ReadResponse](t, w.Result()); len(v.RItemList.Items) != 1 {
			t.Errorf("%d items", len(v.RItemList.Items))
		}
	}
	if resp := postSOAP(t, h, big); resp.StatusCode != http.StatusOK {
		t.Errorf("status %d once the others were done, want 200", resp.StatusCode)
	}
	if used := h.memory.used.Load(); used != 0 {
		t.Errorf("%d bytes still counted with no request in flight", used)
	}
}

// TestMemoryBudget_FaultHoldsNothing: a client can take the fault as slowly
// as anything else. The part of the response that did fit must be given up
// before.
func TestMemoryBudget_FaultHoldsNothing(t *testing.T) {
	h, _, _ := budgetHandler(t)
	h.memory.take(2<<20 + 512<<10)
	others := h.memory.used.Load()
	w := &firstWrite{ResponseRecorder: httptest.NewRecorder()}
	w.do = func() {
		if used := h.memory.used.Load() - others; used != 0 {
			t.Errorf("%d bytes are held while the fault is sent", used)
		}
	}
	h.ServeHTTP(w, soapPost(strings.NewReader(readRequestBody([]string{"Big"}))))
	wantOverload(t, w.Result())
}

// TestMemoryBudget_Bodies: a body counts for what has arrived of it, not
// for the length the client announced, and stops counting with the request.
func TestMemoryBudget_Bodies(t *testing.T) {
	h, metrics, _ := budgetHandler(t)
	h.memory.limit = 300 << 10
	pr, pw := io.Pipe()
	r := soapPost(pr)
	r.ContentLength = 256 << 10
	done := make(chan *http.Response, 1)
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		_ = pr.Close() // or the writes below would wait forever
		done <- w.Result()
	}()
	_, _ = io.WriteString(pw, "<")
	_, _ = io.WriteString(pw, " ")
	if used := h.memory.used.Load(); used != 0 {
		t.Errorf("%d bytes counted for the announcement of a body", used)
	}
	// Doubling its buffer, it holds 256 KiB of the 300 KiB plus allowance.
	_, _ = io.WriteString(pw, strings.Repeat(" ", 200<<10))
	_, _ = io.WriteString(pw, " ")
	other := soapPost(strings.NewReader(strings.Repeat(" ", 250<<10)))
	other.Header.Set("Content-Type", "application/soap+xml")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, other)
	if !strings.Contains(w.Body.String(), soap.NS12) {
		t.Errorf("a SOAP 1.2 client is answered %s", w.Body)
	}
	wantOverload(t, w.Result())
	if n := metrics.count("unknown:memory_budget"); n != 1 {
		t.Errorf("counted %d times", n)
	}
	_ = pw.Close()
	<-done
	if used := h.memory.used.Load(); used != 0 {
		t.Errorf("%d bytes still counted with no request in flight", used)
	}
}

// TestMemoryBudget_Decoding: 200 KB of empty elements take megabytes once
// decoded. They are refused before that, in the client's SOAP version.
func TestMemoryBudget_Decoding(t *testing.T) {
	h, _, _ := budgetHandler(t)
	body := strings.Replace(opElement("Read", "", "<ItemList>"+strings.Repeat("<Items/>", 25_000)+"</ItemList>"), soap.NS11, soap.NS12, 1)
	var w *httptest.ResponseRecorder
	took := allocatedDuring(func() {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, soapPost(strings.NewReader(body)))
	})
	if !strings.Contains(w.Body.String(), soap.NS12) || !strings.Contains(w.Body.String(), "E_OUTOFMEMORY") {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
	if took > 2<<20 {
		t.Errorf("%d bytes allocated for a request that was to be refused", took)
	}
}

// TestMemoryBudget_TextIsNotMarkup: characters in a value that mean
// something in a tag cost no more than others. A string of 1.4 MB of "="
// was refused by an idle server, however often it was sent.
func TestMemoryBudget_TextIsNotMarkup(t *testing.T) {
	const size = 1_400_000
	for name, value := range map[string]string{
		"equals signs":     strings.Repeat("=", size),
		"base64":           strings.Repeat("QUJDRA==", size/8),
		"settings":         strings.Repeat("a=1;", size/4),
		"XML in a CDATA":   "<![CDATA[" + strings.Repeat(`<a b="1"/>`, size/10) + "]]>",
		"a comment beside": "<!--" + strings.Repeat("<a b='", size/6) + "-->x",
	} {
		h := newTestHandler(t, amplifyingBackend(), Config{MaxBufferedBytes: 48 << 20}, nil)
		if f := decodeFault(t, postSOAP(t, h, writeRequestBody("A", "string", value, false))); f != nil {
			t.Errorf("%s: %v", name, f)
		}
	}
}

// TestMemoryBudget_UsedUp pins which requests Config.MaxBufferedBytes says
// are served while others hold all of it.
func TestMemoryBudget_UsedUp(t *testing.T) {
	h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
	h.memory.take(h.memory.limit)
	for name, tc := range map[string]struct {
		items int
		item  string
	}{
		"name and handle": {100, `<Items ItemName="Plant.Tag0001" ClientItemHandle="0001"/>`},
		"everything":      {50, `<Items ItemPath="Path" ItemName="Plant.Tag0001" ClientItemHandle="0001" ReqType="xsd:float" MaxAge="1000"/>`},
	} {
		body := opElement("Read", "", `<Options ReturnItemName="true" ReturnItemTime="true"/><ItemList>`+strings.Repeat(tc.item, tc.items)+`</ItemList>`)
		if f := decodeFault(t, postSOAP(t, h, body)); f != nil {
			t.Errorf("a Read of %d items, %s: %v", tc.items, name, f)
		}
	}
}

// TestMemoryBudget_NeverEnough: a request the whole budget is too small for
// must not be told to try again later.
func TestMemoryBudget_NeverEnough(t *testing.T) {
	for name, body := range map[string]string{
		// 240 KB take 5 MB once decoded, and there are 3.
		"decoding": opElement("Read", "", "<ItemList>"+strings.Repeat("<Items/>", 25_000)+"</ItemList>"),
		// Some 2 MB decoded beside a response of 1.4, both within limits.
		"response": strings.Replace(readRequestBody([]string{"Big"}), "<ItemList>",
			strings.Repeat("<x/>", 10_000)+"<ItemList>", 1),
	} {
		h, metrics, log := budgetHandler(t)
		f := decodeFault(t, postSOAP(t, h, body))
		if f == nil || f.Code.Local != "E_OUTOFMEMORY" {
			t.Fatalf("%s: fault %v, want E_OUTOFMEMORY", name, f)
		}
		if strings.Contains(f.Text, "later") || !strings.Contains(f.Text, "larger") {
			t.Errorf("%s: the client is told %q", name, f.Text)
		}
		if n := metrics.count("unknown:request_too_large") + metrics.count("Read:request_too_large"); n != 1 {
			t.Errorf("%s: counted %v", name, metrics.causes)
		}
		if !strings.Contains(strings.Join(log.Lines(), "\n"), "Config.MaxBufferedBytes") {
			t.Errorf("%s: the log does not name the limit: %v", name, log.Lines())
		}
	}
}

// TestDecodeCost_CoversMarkup compares the estimate with what encoding/xml
// finds, on documents made up of whatever could mislead a scanner.
func TestDecodeCost_CoversMarkup(t *testing.T) {
	pieces := []string{"<a>", "</a>", "<a/>", "<a b='=' c=\"'>\">", "<a b = '1'>", "<!--", "-->", "<!-- ' -->", "<![CDATA[", "]]>",
		"<![CDATA[<a b=''>\"]]>", "<?p ", "?>", "<?p '?>", "<!D '", ">", "<!D [<!E '>'>]>", "'", "\"", "=", "x", "&lt;", " ", "<", "é"}
	rnd := rand.New(rand.NewPCG(1, 2))
	compared := 0
	for range 200_000 {
		var doc strings.Builder
		for range 1 + rnd.IntN(12) {
			doc.WriteString(pieces[rnd.IntN(len(pieces))])
		}
		d, nodes := xml.NewDecoder(strings.NewReader(doc.String())), int64(0)
		for {
			tok, err := d.RawToken()
			if err != nil {
				break
			}
			if e, ok := tok.(xml.StartElement); ok {
				nodes += 1 + int64(len(e.Attr))
			}
		}
		compared += int(nodes)
		if got := markupNodes([]byte(doc.String())); got < nodes {
			t.Fatalf("%q: counted %d, encoding/xml found %d", doc.String(), got, nodes)
		}
	}
	if compared < 100_000 {
		t.Errorf("only %d elements and attributes were compared", compared)
	}
	for doc, want := range map[string]int64{
		`<a b="1" c='='>x=y</a>`:     3,
		`<a><![CDATA[<a b=""]]></a>`: 1,
		`<!-- <a b=""> --><a/>`:      1,
		"<\x00a\x00 \x00b\x00=\x00":  2, // UTF-16
	} {
		if got := markupNodes([]byte(doc)); got != want {
			t.Errorf("%q: counted %d, want %d", doc, got, want)
		}
	}
}

// TestMemoryBudget_ReturnedAfterPanic: the account is closed however a
// request ends.
func TestMemoryBudget_ReturnedAfterPanic(t *testing.T) {
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: panicReader{}}, Config{}, nil)
	body := strings.Replace(readRequestBody([]string{"A"}), "<ItemList>", "<!--"+strings.Repeat("x", 300<<10)+"--><ItemList>", 1)
	postSOAP(t, h, body)
	if used := h.memory.used.Load(); used != 0 {
		t.Errorf("%d bytes still counted", used)
	}
}

func TestRequestMemory(t *testing.T) {
	b := &memoryBudget{limit: 100}
	m, other := &requestMemory{budget: b}, &requestMemory{budget: b}
	if m.reserve(requestAllowance) != nil || b.used.Load() != 0 {
		t.Fatalf("the allowance draws on the budget: %d", b.used.Load())
	}
	if m.reserve(60) != nil || b.used.Load() != 60 {
		t.Fatalf("used %d, want 60", b.used.Load())
	}
	if !errors.Is(other.reserve(requestAllowance+41), errBudgetExhausted) || b.used.Load() != 60 || other.held != 0 {
		t.Fatalf("41 more fit into 40, or left a trace: used %d, held %d", b.used.Load(), other.held)
	}
	if !errors.Is(other.reserve(requestAllowance+100), errBudgetExhausted) || !errors.Is(other.reserve(requestAllowance+101), errBudgetTooSmall) {
		t.Fatal("what fits alone is not told from what never does")
	}
	if other.reserve(requestAllowance+40) != nil {
		t.Fatal("40 more do not fit into 40")
	}
	m.release(70)
	if b.used.Load() != 40 {
		t.Fatalf("used %d after a release beyond the allowance, want 40", b.used.Load())
	}
	m.close()
	other.close()
	if b.used.Load() != 0 {
		t.Fatalf("used %d at the end", b.used.Load())
	}
	off := &requestMemory{budget: &memoryBudget{limit: -1}}
	if off.reserve(1<<50) != nil {
		t.Error("a negative limit must mean none")
	}
}

func TestReadAccounted(t *testing.T) {
	for _, n := range []int{0, 1, 511, minBufferChunk - 1, minBufferChunk, minBufferChunk + 1, 100_000} {
		want := bytes.Repeat([]byte("0123456"), n/7+1)[:n]
		for _, size := range []int64{-1, int64(n), int64(n / 2), int64(3 * n)} {
			mem := &requestMemory{budget: &memoryBudget{limit: 1 << 20}}
			got, err := readAccounted(iotest.HalfReader(bytes.NewReader(want)), size, mem)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%d bytes announced as %d: read %d, %v", n, size, len(got), err)
			}
			if mem.held != int64(cap(got)) {
				t.Errorf("%d bytes announced as %d: accounted for %d, holds %d", n, size, mem.held, cap(got))
			}
		}
	}
}

// firstWrite calls do before it accepts the first write.
type firstWrite struct {
	*httptest.ResponseRecorder
	once sync.Once
	do   func()
}

func (w *firstWrite) Write(p []byte) (int, error) {
	w.once.Do(w.do)
	return w.ResponseRecorder.Write(p)
}

// TestResponseBuffer_SentInPieces: the pieces are the content, each is
// given up when sent, and the client has as long as for a single write.
func TestResponseBuffer_SentInPieces(t *testing.T) {
	mem := &requestMemory{budget: &memoryBudget{limit: 1 << 30}}
	b := responseBuffer{mem: mem}
	var want bytes.Buffer
	for i := range 300 {
		p := bytes.Repeat([]byte{byte(i)}, i*17)
		want.Write(p)
		if n, err := b.Write(p); n != len(p) || err != nil {
			t.Fatal(n, err)
		}
	}
	if over := mem.held - int64(want.Len()); b.Len() != want.Len() || over < 0 || over > maxBufferChunk {
		t.Errorf("%d bytes accounted for %d, len %d", mem.held, want.Len(), b.Len())
	}
	rec := &firstWrite{ResponseRecorder: httptest.NewRecorder()}
	const rate = 1 << 20
	w := &deadlineWriter{ResponseWriter: rec, timeout: time.Hour, minRate: rate}
	var budget time.Time
	rec.do = func() { budget = w.budget }
	start := time.Now()
	if err := b.sendTo(w); err != nil {
		t.Fatal(err)
	}
	if !w.budget.Equal(budget) {
		t.Errorf("the client was given %v at first and %v in the end, want all of it from the start",
			budget.Sub(start), w.budget.Sub(start))
	}
	if !bytes.Equal(rec.Body.Bytes(), want.Bytes()) {
		t.Error("the content was altered")
	}
	earned := w.budget.Sub(start) - time.Hour - w.timeFor(want.Len())
	if earned < -time.Millisecond || earned > time.Minute {
		t.Errorf("the budget differs by %v from that of one write", earned)
	}
	if mem.held != 0 {
		t.Errorf("%d bytes still held", mem.held)
	}
}
