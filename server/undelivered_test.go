package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// lossyWriter is the connection to a client that goes away. A small reply
// only fails when it is flushed, a large one already while it is written.
type lossyWriter struct {
	*httptest.ResponseRecorder
	writeErr, flushErr error
	onWrite            func()
}

func (w *lossyWriter) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(p)
}

func (w *lossyWriter) FlushError() error { return w.flushErr }

// losses are the ways a reply can get lost. arm is called with the function
// that cancels the request's context, which is what net/http does when the
// client closes the connection, and returns what ErrorText then does.
var losses = map[string]struct {
	w         lossyWriter
	errorText func(cancel func())
}{
	"while writing":             {w: lossyWriter{writeErr: errors.New("connection reset")}},
	"while flushing":            {w: lossyWriter{flushErr: errors.New("connection reset")}},
	"client gone before":        {errorText: func(cancel func()) { cancel() }},
	"panic building the answer": {errorText: func(func()) { panic("ErrorText") }},
}

// postLossy posts body, and lets the reply get lost in the given way. body
// must provoke a result code, so that ErrorText is called.
func postLossy(h *Handler, body, loss string, onWrite func()) {
	l := losses[loss]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.cfg.ErrorText = func(c xmlda.ErrorCode, _ string) string {
		if l.errorText != nil {
			l.errorText(cancel)
		}
		return c.Local
	}
	defer func() { h.cfg.ErrorText = nil }()
	l.w.ResponseRecorder, l.w.onWrite = httptest.NewRecorder(), onWrite
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "text/xml")
	h.ServeHTTP(&l.w, req)
}

// TestSubscribe_UndeliveredReplyLeavesNoSubscription: the client can neither
// poll nor cancel a subscription whose handle it never got, and will create
// another one when it tries again. Only a reply that could not be encoded
// used to be rolled back, not one that could not be sent.
func TestSubscribe_UndeliveredReplyLeavesNoSubscription(t *testing.T) {
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	body := opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="A"/><Items ItemName="unknown"/></ItemList>`)
	for loss := range losses {
		t.Run(loss, func(t *testing.T) {
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, nil)
			postLossy(h, body, loss, nil)
			if n := h.subs.Count(); n != 0 {
				t.Errorf("%d subscriptions exist that no client knows of", n)
			}
		})
	}
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r}, Config{ReapInterval: time.Hour}, nil)
	if got := decodeResponse[xmlda.SubscribeResponse](t, postSOAP(t, h, body)); got.ServerSubHandle == "" || h.subs.Count() != 1 {
		t.Errorf("a delivered reply: handle %q, %d subscriptions", got.ServerSubHandle, h.subs.Count())
	}
}
