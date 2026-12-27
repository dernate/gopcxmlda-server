// Package capture records what the server answers while the tests run, so
// that internal/schemacheck can validate it. Package server uses it only if
// it is built with the tag gopcxmlda_capture; nothing here is part of an
// ordinary build of the library.
package capture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// Tag is the build tag that makes package server record its responses, and
// DirEnv the environment variable with the existing directory they go to.
// Without the latter nothing is recorded.
const (
	Tag    = "gopcxmlda_capture"
	DirEnv = "GOPCXMLDA_CAPTURE_DIR"
)

// maxRequest is how much of a request is kept: it is there to be read by
// whoever looks into an invalid response.
const maxRequest = 64 << 10

// Record is what is known about one response.
type Record struct {
	// Test is the function that sent the request or, if that came over a
	// connection, the one that made the handler.
	Test        string `json:"test"`
	Method      string `json:"method"`
	Status      int    `json:"status"`
	ContentType string `json:"contentType"`
	// ContentLength is the header's value, or -1.
	ContentLength int64 `json:"contentLength"`
	// Size is how many bytes the handler wrote, and Body names the file
	// with them; "" if there were none.
	Size int64  `json:"size"`
	Body string `json:"body,omitempty"`
	// Request names the file with the beginning of the request body.
	Request string `json:"request,omitempty"`
	// SendError is the first error of the connection, after which the
	// handler may rightly have given up on the rest of the body.
	SendError string `json:"sendError,omitempty"`
}

// ReadIndex returns the records of all test processes that wrote to dir.
func ReadIndex(dir string) ([]Record, error) {
	files, err := filepath.Glob(filepath.Join(dir, "index-*.jsonl"))
	if err != nil {
		return nil, err
	}
	var records []Record
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		for dec.More() {
			var r Record
			if err := dec.Decode(&r); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			records = append(records, r)
		}
	}
	return records, nil
}

// Origin returns the test function that is running on this goroutine, which
// may be one that was given to t.Run by name, or "" if there is none.
func Origin() string {
	pcs := make([]uintptr, 256)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	caller := ""
	for {
		f, more := frames.Next()
		// "example.org/pkg.TestName.func1": the package's path may have dots.
		dir := strings.LastIndexByte(f.Function, '/') + 1
		pkg, symbol, _ := strings.Cut(f.Function[dir:], ".")
		symbol, _, _ = strings.Cut(symbol, ".")
		for _, prefix := range []string{"Test", "Example", "Fuzz", "Benchmark"} {
			if strings.HasPrefix(symbol, prefix) && strings.HasSuffix(f.File, "_test.go") {
				return f.Function[:dir] + pkg + "." + symbol
			}
		}
		if f.Function == "testing.tRunner" {
			return caller
		}
		caller = f.Function
		if !more {
			return ""
		}
	}
}

// Response records what is written to w in answer to r. The returned
// function must be called when the handler is done. madeBy is the Origin of
// the handler.
func Response(madeBy string, w http.ResponseWriter, r *http.Request) (http.ResponseWriter, func()) {
	dir := os.Getenv(DirEnv)
	if dir == "" {
		return w, func() {}
	}
	rec := &recorder{ResponseWriter: w, dir: dir, hash: sha256.New()}
	rec.record.Method = r.Method
	rec.record.Test = Origin()
	if rec.record.Test == "" {
		rec.record.Test = madeBy
	}
	if rec.record.Test == "" {
		rec.record.Test = "unknown test of " + filepath.Base(os.Args[0])
	}
	if r.Body != nil {
		rec.request = &requestTee{ReadCloser: r.Body}
		r.Body = rec.request
	}
	return rec, rec.finish
}

// requestTee keeps the beginning of what is read of a request.
type requestTee struct {
	io.ReadCloser
	mu   sync.Mutex
	head []byte
}

func (t *requestTee) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.head = append(t.head, p[:min(n, maxRequest-len(t.head))]...)
	return n, err
}

// recorder writes a response's body to a file while it is sent, not to
// memory, which some of the tests measure.
type recorder struct {
	http.ResponseWriter
	dir     string
	request *requestTee
	hash    hash.Hash
	file    *os.File
	record  Record
}

func (w *recorder) WriteHeader(status int) {
	if w.record.Status == 0 {
		w.record.Status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recorder) Write(p []byte) (int, error) {
	if w.record.Status == 0 {
		w.record.Status = http.StatusOK
	}
	if w.file == nil {
		var err error
		w.file, err = os.CreateTemp(w.dir, "writing-*")
		must(err)
	}
	// What the server produced counts, whether or not it can be sent.
	_, err := w.file.Write(p)
	must(err)
	w.hash.Write(p)
	w.record.Size += int64(len(p))
	n, err := w.ResponseWriter.Write(p)
	w.note(err)
	return n, err
}

// FlushError is what http.ResponseController calls.
func (w *recorder) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	w.note(err)
	return err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *recorder) note(err error) {
	if err != nil && w.record.SendError == "" && !errors.Is(err, http.ErrNotSupported) {
		w.record.SendError = err.Error()
	}
}

func (w *recorder) finish() {
	w.record.ContentType = w.Header().Get("Content-Type")
	w.record.ContentLength = -1
	if n, err := strconv.ParseInt(w.Header().Get("Content-Length"), 10, 64); err == nil {
		w.record.ContentLength = n
	}
	if w.file != nil {
		must(w.file.Close())
		w.record.Body = "body-" + hex.EncodeToString(w.hash.Sum(nil))
		// Identical bodies end up in the same file.
		must(os.Rename(w.file.Name(), filepath.Join(w.dir, w.record.Body)))
	}
	if w.request != nil {
		w.request.mu.Lock()
		head := w.request.head
		w.request.mu.Unlock()
		if len(head) > 0 {
			sum := sha256.Sum256(head)
			w.record.Request = "request-" + hex.EncodeToString(sum[:])
			tmp, err := os.CreateTemp(w.dir, "writing-*")
			must(err)
			_, err = tmp.Write(head)
			must(err)
			must(tmp.Close())
			must(os.Rename(tmp.Name(), filepath.Join(w.dir, w.record.Request)))
		}
	}
	line, err := json.Marshal(w.record)
	must(err)
	appendIndex(w.dir, append(line, '\n'))
}

var indexMu sync.Mutex

func appendIndex(dir string, line []byte) {
	indexMu.Lock()
	defer indexMu.Unlock()
	f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("index-%d.jsonl", os.Getpid())),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(err)
	_, err = f.Write(line)
	must(err)
	must(f.Close())
}

// must ends the test process if a response cannot be recorded. A panic
// would be recovered by the handler under test, and the response be missing
// without anybody noticing.
func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "capture: a response could not be recorded:", err)
		os.Exit(3)
	}
}
