package backendtest

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
)

// guard bounds the calls of one check into the backend: a backend that does
// not return must fail the check that called it, and not keep go test waiting.
type guard struct {
	t *testing.T
	// hung holds the names of the methods that did not return, in any check
	// of this Run: they are not given the whole of callWait again, or all
	// checks together would outlast go test.
	hung *sync.Map
	// wrote, if set, is called before every Write.
	wrote func()
}

// within runs call and returns what it returns. If it does not return in
// time, the check ends there, and the goroutine of call is left behind. The
// context of call is done then, so that a backend that looks at it can get out.
// With keep, it otherwise stays until the check ends, as that of a watch must.
//
// It must be called from the goroutine of the check.
func within[R any](g *guard, ctx context.Context, method string, keep bool, call func(context.Context) (R, error)) (R, error) {
	g.t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	if keep {
		g.t.Cleanup(cancel)
	} else {
		defer cancel()
	}
	limit := callWait
	if _, ok := g.hung.Load(method); ok {
		limit = laterWait
	}
	type outcome struct {
		result   R
		err      error
		panicked any
		stack    []byte
	}
	done := make(chan outcome, 1)
	go func() {
		var o outcome
		returned := false
		defer func() {
			if !returned {
				o.panicked, o.stack = recover(), debug.Stack()
			}
			done <- o
		}()
		o.result, o.err = call(ctx)
		returned = true
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case o := <-done:
		if o.panicked != nil {
			panic(fmt.Sprintf("%s panicked: %v\n%s", method, o.panicked, o.stack))
		}
		return o.result, o.err
	case <-timer.C:
		cancel()
		g.hung.Store(method, true)
		g.t.Errorf("%s did not return within %v. The check ends here, and the goroutine of the call is left behind.", method, limit)
		g.t.FailNow()
		panic("unreachable")
	}
}

// backend returns b with every method bounded. What b can do beyond the
// required interfaces, the result can do, too.
func (g *guard) backend(b backend.Backend) backend.Backend {
	out := b
	if b.Status != nil {
		out.Status = guardedStatus{g, b.Status}
	}
	if b.Reader != nil {
		r := guardedReader{g, b.Reader}
		reviser, revises := b.Reader.(backend.SamplingRateReviser)
		notifier, notifies := b.Reader.(backend.ChangeNotifier)
		switch {
		case revises && notifies:
			out.Reader = struct {
				guardedReader
				guardedReviser
				guardedNotifier
			}{r, guardedReviser{g, reviser}, guardedNotifier{g, notifier}}
		case revises:
			out.Reader = struct {
				guardedReader
				guardedReviser
			}{r, guardedReviser{g, reviser}}
		case notifies:
			out.Reader = struct {
				guardedReader
				guardedNotifier
			}{r, guardedNotifier{g, notifier}}
		default:
			out.Reader = r
		}
	}
	if b.Writer != nil {
		out.Writer = guardedWriter{g, b.Writer}
	}
	if b.Browser != nil {
		out.Browser = guardedBrowser{g, b.Browser}
	}
	if b.Properties != nil {
		out.Properties = guardedProperties{g, b.Properties}
	}
	return out
}

type guardedStatus struct {
	g *guard
	b backend.StatusProvider
}

func (s guardedStatus) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	s.g.t.Helper()
	return within(s.g, ctx, "GetStatus", false, s.b.GetStatus)
}

type guardedReader struct {
	g *guard
	b backend.Reader
}

func (r guardedReader) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	r.g.t.Helper()
	return within(r.g, ctx, "Read", false, func(ctx context.Context) ([]backend.Result[backend.ItemSample], error) {
		return r.b.Read(ctx, items)
	})
}

type guardedReviser struct {
	g *guard
	b backend.SamplingRateReviser
}

func (r guardedReviser) ReviseSamplingRates(ctx context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	r.g.t.Helper()
	return within(r.g, ctx, "ReviseSamplingRates", false, func(ctx context.Context) ([]time.Duration, error) {
		return r.b.ReviseSamplingRates(ctx, reqs)
	})
}

type guardedNotifier struct {
	g *guard
	b backend.ChangeNotifier
}

func (n guardedNotifier) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	n.g.t.Helper()
	return within(n.g, ctx, "WatchItems", true, func(ctx context.Context) (<-chan backend.ChangeEvent, error) {
		return n.b.WatchItems(ctx, items)
	})
}

type guardedWriter struct {
	g *guard
	b backend.Writer
}

func (w guardedWriter) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	w.g.t.Helper()
	if w.g.wrote != nil {
		w.g.wrote()
	}
	return within(w.g, ctx, "Write", false, func(ctx context.Context) ([]backend.Result[backend.WriteOutcome], error) {
		return w.b.Write(ctx, items)
	})
}

type guardedBrowser struct {
	g *guard
	b backend.Browser
}

func (br guardedBrowser) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	br.g.t.Helper()
	return within(br.g, ctx, "Browse", false, func(ctx context.Context) (backend.BrowseResult, error) {
		return br.b.Browse(ctx, req)
	})
}

type guardedProperties struct {
	g *guard
	b backend.PropertyReader
}

func (p guardedProperties) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	p.g.t.Helper()
	return within(p.g, ctx, "GetProperties", false, func(ctx context.Context) ([]backend.Result[[]backend.Property], error) {
		return p.b.GetProperties(ctx, reqs)
	})
}
