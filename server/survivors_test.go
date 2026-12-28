package server

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// A client that reads, however slowly, has ResponseWriteTimeout plus the time
// the reply takes at 32 KiB/s, and no longer. The writer takes 10 s for each
// chunk, so that the deadlines run into that bound.
func TestResponseBudget_Is32KiBPerSecond(t *testing.T) { synctest.Test(t, testResponseBudget) }

func testResponseBudget(t *testing.T) {
	const timeout, rate = 30 * time.Second, 32 << 10
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 1<<20)))
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ResponseWriteTimeout: timeout}, bubbleClock{})
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), perWrite: 10 * time.Second}
	start := time.Now()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(readRequestBody([]string{"Big"}))))
	if rec.Code != http.StatusOK || rec.Body.Len() < 1<<20 || len(rec.deadlines) == 0 {
		t.Fatalf("status %d, %d bytes, %d deadlines", rec.Code, rec.Body.Len(), len(rec.deadlines))
	}
	want := timeout + time.Duration(float64(rec.Body.Len())/rate*float64(time.Second))
	got := rec.deadlines[len(rec.deadlines)-1].Sub(start)
	if (got - want).Abs() > time.Millisecond {
		t.Errorf("the last deadline for %d bytes is %v after the start, want %v", rec.Body.Len(), got, want)
	}
}

// A continuation point is what this server issued, to the character: base64
// that differs only in the bits that decoding drops is not.
func TestContinuationToken_UnusedBitsAreNotIgnored(t *testing.T) {
	br := &pagingBrowser{nextCurs: "a"}
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Browser: br}, Config{}, clock.Real{})
	req := wire.BrowseRequest{ItemName: "Plant"}
	token := h.buildContinuationToken(req, "a")
	if !strings.HasSuffix(token, ":"+base64.RawURLEncoding.EncodeToString([]byte("a"))) {
		t.Fatalf("the token does not end in the cursor: %q", token)
	}
	if cursor, ok := h.parseContinuationToken(token, req); !ok || cursor != "a" {
		t.Fatalf("the issued token: %q, %v", cursor, ok)
	}
	// "YQ" and "YR" both decode to "a" if the unused bits are ignored.
	altered := strings.TrimSuffix(token, "Q") + "R"
	if cursor, ok := h.parseContinuationToken(altered, req); ok {
		t.Errorf("an altered token was accepted, cursor %q", cursor)
	}
}
