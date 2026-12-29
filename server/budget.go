package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync/atomic"

	"github.com/dernate/gopcxmlda-server/internal/soap"
)

const (
	// requestAllowance is what every request may hold without drawing on
	// Config.MaxBufferedBytes. It covers GetStatus, a cancel, a small poll,
	// and a Read of 50 to 100 items. Those therefore go on working while
	// large requests, or clients that take minutes to accept a large reply,
	// hold all of the budget.
	requestAllowance = 128 << 10
	// decodedNodeSize is what an element or attribute takes in memory once
	// decoded. Measured on bodies of 4 MiB: 160 bytes for each attribute of
	// a single element, 185 for each empty <Items/>.
	decodedNodeSize = 200
	// decodedTextFactor covers the copies made of the body while it is read
	// and decoded, beside the body itself.
	decodedTextFactor = 2
	// maxBufferChunk is the largest piece a response buffer grows by.
	maxBufferChunk = 256 << 10
	minBufferChunk = 4 << 10
)

var (
	// errBudgetExhausted reports that Config.MaxBufferedBytes has no room
	// for what a request needs next, because of other requests.
	errBudgetExhausted = errors.New("server: Config.MaxBufferedBytes is used up")
	// errBudgetTooSmall reports that it never has, even for this request
	// alone.
	errBudgetTooSmall = errors.New("server: the request needs more than Config.MaxBufferedBytes")
)

// isBudgetError reports whether err is one of the two.
func isBudgetError(err error) bool {
	return errors.Is(err, errBudgetExhausted) || errors.Is(err, errBudgetTooSmall)
}

// memoryBudget is the server-wide count behind Config.MaxBufferedBytes.
type memoryBudget struct {
	limit int64 // <= 0: none
	used  atomic.Int64
}

func (b *memoryBudget) take(n int64) bool {
	for {
		used := b.used.Load()
		if used+n > b.limit {
			return false
		}
		if b.used.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

// requestMemory is what one request holds of the budget. It belongs to the
// request's goroutine. A nil *requestMemory has no limit.
type requestMemory struct {
	budget *memoryBudget
	held   int64 // reserved by the request
	drawn  int64 // of the larger of held and kept, what exceeds requestAllowance
	kept   int64 // what the request can hold without asking, see keep
}

// reserve accounts for n more bytes, which must happen before they are
// allocated. If there is no room it changes nothing, and returns
// errBudgetExhausted or errBudgetTooSmall.
func (m *requestMemory) reserve(n int64) error {
	if m == nil || m.budget.limit <= 0 {
		return nil
	}
	if err := m.draw(m.held + n); err != nil {
		return err
	}
	m.held += n
	return nil
}

// draw makes sure that the request can hold total bytes.
func (m *requestMemory) draw(total int64) error {
	more := total - requestAllowance - m.drawn
	if more <= 0 {
		return nil
	}
	if m.drawn+more > m.budget.limit {
		return errBudgetTooSmall
	}
	if !m.budget.take(more) {
		return errBudgetExhausted
	}
	m.drawn += more
	return nil
}

// keep takes n more bytes than are held now from the budget for the rest of
// the request. Until it holds more than that, reserve cannot fail.
func (m *requestMemory) keep(n int64) error {
	if m == nil || m.budget.limit <= 0 {
		return nil
	}
	if err := m.draw(m.held + n); err != nil {
		return err
	}
	m.kept = m.held + n
	return nil
}

// release gives back n bytes reserved earlier.
func (m *requestMemory) release(n int64) {
	if m == nil || m.budget.limit <= 0 {
		return
	}
	m.held -= n
	if surplus := m.drawn - max(0, max(m.held, m.kept)-requestAllowance); surplus > 0 {
		m.budget.used.Add(-surplus)
		m.drawn -= surplus
	}
}

// roomForResponse returns how many bytes a responseBuffer can hold if no other
// request needs memory. A response that is larger gives errBudgetTooSmall.
func (m *requestMemory) roomForResponse() int64 {
	if m == nil || m.budget.limit <= 0 {
		return math.MaxInt64
	}
	room := m.budget.limit + requestAllowance - m.held
	// The last chunk may be all but empty. It is as large as all the others
	// together, up to maxBufferChunk.
	return max(0, max(room/2, room-maxBufferChunk)-minBufferChunk)
}

// close gives back everything.
func (m *requestMemory) close() {
	if m != nil {
		m.kept = 0
		m.release(m.held)
	}
}

// deadlineWriterOf finds the deadlineWriter ServeHTTP put around the
// response, in w or in what w wraps; nil if there is none, as in a test.
func deadlineWriterOf(w http.ResponseWriter) *deadlineWriter {
	for w != nil {
		if dw, ok := w.(*deadlineWriter); ok {
			return dw
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}

// memoryOf returns the account of the request w answers, or nil if w is
// not from ServeHTTP.
func memoryOf(w http.ResponseWriter) *requestMemory {
	if dw := deadlineWriterOf(w); dw != nil {
		return dw.mem
	}
	return nil
}

// readAccounted reads all of r, accounting for the buffer as it grows. size is
// the announced length, or -1. It only avoids growing beyond it: nothing
// is allocated on the word of a client.
func readAccounted(r io.Reader, size int64, mem *requestMemory) ([]byte, error) {
	var buf []byte
	for {
		if len(buf) == cap(buf) {
			grown := int64(max(minBufferChunk, 2*cap(buf)))
			if size >= int64(len(buf)) {
				// One more, to see the end without growing again.
				grown = min(grown, size+1)
			}
			grown = max(grown, int64(len(buf))+1)
			if err := mem.reserve(grown); err != nil {
				return buf, err
			}
			old := buf
			buf = append(make([]byte, 0, grown), old...)
			mem.release(int64(cap(old)))
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
}

// decodeCost estimates the memory it takes to decode body, beside body
// itself. The size alone does not tell: 4 MiB are one long string or half a
// million elements, and those take 100 MiB.
func decodeCost(body []byte) int64 {
	return int64(len(body))*decodedTextFactor + markupNodes(body)*decodedNodeSize
}

// markupNodes counts the elements and attributes in body, and nothing in
// text, which can be megabytes of base64 or of another XML document. It
// reads quotes, comments and CDATA sections the way encoding/xml does. Where
// body is not well-formed it may count too many, but not fewer than
// encoding/xml finds before it gives up.
func markupNodes(body []byte) int64 {
	everywhere := func(b []byte) int64 {
		return int64(bytes.Count(b, []byte("<")) + bytes.Count(b, []byte("=")))
	}
	if bytes.IndexByte(body, 0) >= 0 {
		// UTF-16, in which half of a character can look like a delimiter.
		return everywhere(body)
	}
	var nodes int64
	for {
		_, rest, found := bytes.Cut(body, []byte("<"))
		if !found {
			return nodes
		}
		body = rest
		var end string
		switch {
		case bytes.HasPrefix(body, []byte("/")):
			continue
		case bytes.HasPrefix(body, []byte("!--")):
			body, end = body[len("!--"):], "-->"
		case bytes.HasPrefix(body, []byte("![CDATA[")):
			end = "]]>"
		case bytes.HasPrefix(body, []byte("?")):
			end = "?>"
		case bytes.HasPrefix(body, []byte("!")):
			// A DOCTYPE, with a syntax of its own. No request needs one.
			return nodes + everywhere(body)
		}
		if end != "" {
			if _, body, found = bytes.Cut(body, []byte(end)); !found {
				return nodes
			}
			continue
		}
		nodes++
		var quote byte
		i := 0
		for ; i < len(body) && (quote != 0 || body[i] != '>'); i++ {
			switch c := body[i]; {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'':
				quote = c
			case c == '=':
				nodes++
			}
		}
		body = body[i:]
	}
}

// responseBuffer collects a response in pieces. Unlike a bytes.Buffer it
// never holds more than one piece beyond its content, and no second copy
// while it grows.
type responseBuffer struct {
	mem    *requestMemory
	chunks [][]byte
	size   int
	// refused is why the budget refused a piece, for refuseMemory.
	refused error
}

func (b *responseBuffer) Len() int { return b.size }

// capacity returns what b holds of the budget.
func (b *responseBuffer) capacity() (n int64) {
	for _, c := range b.chunks {
		n += int64(cap(c))
	}
	return n
}

func (b *responseBuffer) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		last := len(b.chunks) - 1
		if last < 0 || len(b.chunks[last]) == cap(b.chunks[last]) {
			n := min(max(minBufferChunk, b.size), maxBufferChunk)
			if err := b.mem.reserve(int64(n)); err != nil {
				b.refused = err
				return written, err
			}
			b.chunks = append(b.chunks, make([]byte, 0, n))
			last++
		}
		c := b.chunks[last]
		n := min(len(p)-written, cap(c)-len(c))
		b.chunks[last] = append(c, p[written:written+n]...)
		written += n
		b.size += n
	}
	return written, nil
}

// sendTo announces the content to w and writes it.
func (b *responseBuffer) sendTo(w http.ResponseWriter) error {
	if dw := deadlineWriterOf(w); dw != nil {
		dw.expect(b.size)
	}
	return b.writeTo(w)
}

// writeTo writes the content to w, giving up each piece once it is sent: a
// client may take minutes to accept them all. Afterwards b is empty, also if
// there was an error.
func (b *responseBuffer) writeTo(w http.ResponseWriter) error {
	defer b.discard()
	for i, c := range b.chunks {
		if _, err := w.Write(c); err != nil {
			return err
		}
		b.chunks[i] = nil
		b.mem.release(int64(cap(c)))
	}
	return nil
}

// cutTail takes the last n bytes, or all there are, off the content.
func (b *responseBuffer) cutTail(n int) []byte {
	n = min(n, b.size)
	tail := make([]byte, n)
	for n > 0 {
		last := len(b.chunks) - 1
		c := b.chunks[last]
		k := min(n, len(c))
		copy(tail[n-k:n], c[len(c)-k:])
		n -= k
		b.size -= k
		if b.chunks[last] = c[:len(c)-k]; k == len(c) {
			b.chunks = b.chunks[:last]
			b.mem.release(int64(cap(c)))
		}
	}
	return tail
}

// discard gives up the content.
func (b *responseBuffer) discard() {
	for _, c := range b.chunks {
		b.mem.release(int64(cap(c)))
	}
	b.chunks, b.size = nil, 0
}

// refuseMemory answers a request for which requestMemory.reserve returned
// err. One that would not fit into an idle server either is not told to try
// again.
//
// ofRequest says that the memory was for the request alone. If it does not fit,
// it never will, and the fault is the sender's; how much there is to return can
// change.
func (h *Handler) refuseMemory(w http.ResponseWriter, version soap.Version, opName string, err error, ofRequest bool) {
	h.log.Warn("request refused by a configured limit", "operation", opName,
		"limit", "Config.MaxBufferedBytes", "value", h.cfg.MaxBufferedBytes, "reason", err.Error())
	if !errors.Is(err, errBudgetTooSmall) {
		h.refuseOverload(w, version, opName, "memory_budget", "the server is at the limit of its capacity; try again later")
		return
	}
	h.metrics.IncRequestError(opName, "request_too_large")
	f := limitExceededFault(fmt.Sprintf(
		"the request, with its response, is larger than the %d bytes of memory this server is configured to use", h.cfg.MaxBufferedBytes))
	f.Sender = ofRequest
	writeFault(w, version, f)
}

// refuseBusy answers a request in excess of the limit on concurrent ones;
// kind is "" or the operation that has its own, followed by a space.
func (h *Handler) refuseBusy(w http.ResponseWriter, version soap.Version, opName, kind string, limit int) {
	h.refuseOverload(w, version, opName, "busy", fmt.Sprintf(
		"the server is already processing the %d %srequests it is configured to process at a time; try again later", limit, kind))
}

// refuseOverload answers a request the server has no capacity for at the
// moment. Every such answer is given here. cause is the one counted:
// "busy" for a lack of request slots, "memory_budget" for one of memory.
//
// The code is E_OUTOFMEMORY, which is in the "Faults" table of every
// operation, and what this server answers at most of its other limits. Others
// have answers of their own: a request nested beyond Config.MaxElementDepth,
// for example, gets a fault of the sender without an OPC code, and an item name
// beyond Config.MaxIdentifierLength E_INVALIDITEMNAME.
//
// E_BUSY is not the code for this: it says that the server "is currently
// processing another polled refresh for one or more of the subscriptions"
// (§3.1.9, p.37), which a client answers by waiting for its own other request
// to end.
//
// The fault goes past the faultWriter: Config.ErrorText is not asked, since
// it would run without a slot, however many requests are refused.
func (h *Handler) refuseOverload(w http.ResponseWriter, version soap.Version, opName, cause, text string) {
	h.metrics.IncRequestError(opName, cause)
	version = answeredIn(w, version) // w is passed by below
	if dw := deadlineWriterOf(w); dw != nil {
		w = dw
	}
	writeFault(w, version, limitExceededFault(text))
}
