package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync/atomic"

	"github.com/dernate/gopcxmlda-server/soap"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

const (
	// requestAllowance is what every request may hold without drawing on
	// Config.MaxBufferedBytes. It covers GetStatus, a cancel, a poll, and a
	// Read or Write of about a hundred items. Those therefore go on
	// working while large requests, or clients that take minutes to accept
	// a large reply, hold all of the budget.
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

// errBudgetExhausted reports that Config.MaxBufferedBytes has no room for
// what a request needs next.
var errBudgetExhausted = errors.New("server: Config.MaxBufferedBytes is used up")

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
	drawn  int64 // of that, what exceeds requestAllowance
}

// reserve accounts for n more bytes, which must happen before they are
// allocated. It reports false, and changes nothing, if there is no room.
func (m *requestMemory) reserve(n int64) bool {
	if m == nil || m.budget.limit <= 0 {
		return true
	}
	if more := m.held + n - requestAllowance - m.drawn; more > 0 {
		if !m.budget.take(more) {
			return false
		}
		m.drawn += more
	}
	m.held += n
	return true
}

// release gives back n bytes reserved earlier.
func (m *requestMemory) release(n int64) {
	if m == nil || m.budget.limit <= 0 {
		return
	}
	m.held -= n
	if surplus := m.drawn - max(0, m.held-requestAllowance); surplus > 0 {
		m.budget.used.Add(-surplus)
		m.drawn -= surplus
	}
}

// close gives back everything.
func (m *requestMemory) close() { m.release(m.held) }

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
			if !mem.reserve(grown) {
				return buf, errBudgetExhausted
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
	nodes := bytes.Count(body, []byte("<")) - bytes.Count(body, []byte("</")) + bytes.Count(body, []byte("="))
	return int64(len(body))*decodedTextFactor + int64(nodes)*decodedNodeSize
}

// responseBuffer collects a response in pieces. Unlike a bytes.Buffer it
// never holds more than one piece beyond its content, and no second copy
// while it grows.
type responseBuffer struct {
	mem    *requestMemory
	chunks [][]byte
	size   int
	// exhausted is set once the budget refused a piece.
	exhausted bool
}

func (b *responseBuffer) Len() int { return b.size }

func (b *responseBuffer) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		last := len(b.chunks) - 1
		if last < 0 || len(b.chunks[last]) == cap(b.chunks[last]) {
			n := min(max(minBufferChunk, b.size), maxBufferChunk)
			if !b.mem.reserve(int64(n)) {
				b.exhausted = true
				return written, errBudgetExhausted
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

// sendTo writes the content to w, giving up each piece once it is sent: a
// client may take minutes to accept them all.
func (b *responseBuffer) sendTo(w http.ResponseWriter) {
	if dw := deadlineWriterOf(w); dw != nil {
		dw.expect(b.size)
	}
	for i, c := range b.chunks {
		if _, err := w.Write(c); err != nil {
			break // recorded by deadlineWriter
		}
		b.chunks[i] = nil
		b.mem.release(int64(cap(c)))
	}
	b.discard()
}

// discard gives up the content.
func (b *responseBuffer) discard() {
	for _, c := range b.chunks {
		b.mem.release(int64(cap(c)))
	}
	b.chunks, b.size = nil, 0
}

// refuseOverload answers a request the server has no capacity for at the
// moment. Every such answer is given here. cause is the one counted:
// "busy" for a lack of request slots, "memory_budget" for one of memory.
//
// The code is E_OUTOFMEMORY, which is in the "Faults" table of every
// operation. E_BUSY is not: it says that the server "is currently
// processing another polled refresh for one or more of the subscriptions"
// (§3.1.9), and a client that believes this looks for a poll of its own.
func (h *Handler) refuseOverload(w http.ResponseWriter, version soap.Version, opName, cause string) {
	h.metrics.IncRequestError(opName, cause)
	if cause == "memory_budget" {
		h.log.Warn("request refused by a configured limit", "operation", opName,
			"limit", "Config.MaxBufferedBytes", "value", h.cfg.MaxBufferedBytes)
	}
	writeFault(w, version, fault(xmlda.ErrOutOfMemory, "the server is at the limit of its capacity; try again later"))
}
