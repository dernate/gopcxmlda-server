package capture

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// brokenWriter fails like a connection whose client is gone.
type brokenWriter struct{ http.ResponseWriter }

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("connection reset") }

func answer(w http.ResponseWriter, r *http.Request, body string) {
	w, done := Response("pkg.TestThatMadeTheHandler", w, r)
	defer done()
	buf := make([]byte, 100)
	_, _ = r.Body.Read(buf)
	w.Header().Set("Content-Type", "text/xml")
	w.Header().Set("Content-Length", "6")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(body[:3]))
	_, _ = w.Write([]byte(body[3:]))
}

// answerWithoutATest is for goroutines, whose stack then has no test.
func answerWithoutATest() {
	answer(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("question")), "abcdef")
}

func TestResponseRecordsWhatIsWritten(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DirEnv, dir)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(answerWithoutATest)
	}
	wg.Wait()
	rec := httptest.NewRecorder()
	func() { // is part of the test
		answer(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("question")), "uvwxyz")
	}()
	if rec.Body.String() != "uvwxyz" || rec.Code != http.StatusInternalServerError {
		t.Errorf("the client got %d %q", rec.Code, rec.Body)
	}
	answer(brokenWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("question")), "abcdef")

	records, err := ReadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 22 {
		t.Fatalf("%d records, want 22", len(records))
	}
	for i, r := range records {
		want, wantTest, wantErr := "abcdef", "pkg.TestThatMadeTheHandler", ""
		if i == 20 {
			want = "uvwxyz"
		}
		if i >= 20 {
			wantTest = "github.com/dernate/gopcxmlda-server/internal/capture.TestResponseRecordsWhatIsWritten"
		}
		if i == 21 {
			wantErr = "connection reset"
		}
		if r.Test != wantTest || r.Status != http.StatusInternalServerError || r.ContentType != "text/xml" ||
			r.ContentLength != 6 || r.Size != 6 || r.Method != http.MethodPost || r.SendError != wantErr {
			t.Errorf("record %d: %+v", i, r)
		}
		for name, want := range map[string]string{r.Body: want, r.Request: "question"} {
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
				t.Errorf("record %d: file %s has %q, %v; want %q", i, name, got, err, want)
			}
		}
	}
	// Two bodies and one request, each stored once, and one index.
	if files, _ := os.ReadDir(dir); len(files) != 4 {
		t.Errorf("files: %v, want 4", files)
	}
}

func TestResponseWithoutADirectoryDoesNothing(t *testing.T) {
	t.Setenv(DirEnv, "")
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("question"))
	body := r.Body
	w, done := Response("", rec, r)
	done()
	if w != http.ResponseWriter(rec) || r.Body != body {
		t.Error("the writer or the request was replaced")
	}
}

func TestOriginOfASubtestWithAName(t *testing.T) {
	origins := make(chan string, 1)
	t.Run("sub", func(t *testing.T) { origins <- Origin() })
	if got := shorten(<-origins); got != "capture.TestOriginOfASubtestWithAName" {
		t.Errorf("a function literal: %q", got)
	}
	t.Run("named", namedSubtest)
	go func(report func(string)) { report(Origin()) }(func(s string) { origins <- s })
	if got := shorten(<-origins); got != "capture.TestOriginOfASubtestWithAName" {
		t.Errorf("a goroutine of the test: %q", got)
	}
}

func namedSubtest(t *testing.T) {
	if got := shorten(Origin()); got != "capture.namedSubtest" {
		t.Errorf("a function by its name: %q", got)
	}
}

func shorten(s string) string { return s[strings.LastIndexByte(s, '/')+1:] }
