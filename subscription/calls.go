package subscription

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Backend calls made on behalf of subscriptions.
//
// A context deadline is a request to stop, not a mechanism that stops
// anything: a backend blocked in a device library returns when it likes,
// or never. Every call this package makes therefore goes through
// callBackend, which stops WAITING when Config.CallBackend says so. The
// abandoned call itself keeps running — Go cannot stop it — which is why
// callGate limits how many of those may pile up.

// Operation names passed to Config.CallBackend.
const (
	opSubscribe = "Subscribe"
	opPoll      = "SubscriptionPoll"
)

// errCallRefused reports that a call was not made because too many earlier
// ones have not returned. It is a context.DeadlineExceeded, so that it is
// reported as E_TIMEDOUT exactly like the calls that caused it.
var errCallRefused = fmt.Errorf("subscription: backend call not attempted, earlier calls have not returned: %w",
	context.DeadlineExceeded)

// errGateContended is the errCallRefused of a call that merely arrived
// while another one was probing the backend at callGate's limit. It says
// nothing about the items the call was for.
var errGateContended = fmt.Errorf("another call is testing the backend: %w", errCallRefused)

// stuckCallsPerPoll times Config.MaxConcurrentPolls is how many abandoned
// calls may be outstanding across all subscriptions before callGate starts
// refusing new ones. Generous, because an abandoned call costs little more
// than a parked goroutine while a refused one costs a healthy item its
// sample; the limit that normally applies is the per-subscription one.
const stuckCallsPerPoll = 32

// maxRetryBackoff caps callGate's retry interval, as a multiple of its
// base interval.
const maxRetryBackoff = 32

// callGate limits how many abandoned, still-running backend calls may
// exist. Below its limit it admits every call. At the limit it admits one
// at a time, and after each of those that is abandoned too it waits twice
// as long before the next.
//
// It keeps probing rather than refusing outright because calls that never
// return say nothing about whether NEW calls would: a device that was
// rebooted answers again while the calls it swallowed stay stuck for good,
// and a hard limit would then end polling until the process is restarted.
type callGate struct {
	limit int
	base  time.Duration

	mu      sync.Mutex
	stuck   int
	probing bool
	wait    time.Duration
	retryAt time.Time
}

// admit returns nil if a call may start at now, errCallRefused or
// errGateContended otherwise. Every admitted call must be followed by
// exactly one of returned, abandoned or withdraw; probe is to be handed
// back to it.
func (g *callGate) admit(now time.Time) (probe bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.stuck < g.limit:
		return false, nil
	case g.probing:
		return false, errGateContended
	case now.Before(g.retryAt):
		return false, errCallRefused
	}
	g.probing = true
	return true, nil
}

// returned records that an admitted call returned in time.
func (g *callGate) returned(probe bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if probe {
		g.probing = false
	}
	g.wait, g.retryAt = 0, time.Time{}
}

// abandoned records that the caller gave up on an admitted call at now.
// The call still counts until released is called.
func (g *callGate) abandoned(now time.Time, probe bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stuck++
	if probe {
		g.probing = false
		g.wait = min(2*g.wait, maxRetryBackoff*g.base)
	}
	if g.stuck >= g.limit {
		g.wait = max(g.wait, g.base)
		g.retryAt = now.Add(g.wait)
	}
}

// released records that an abandoned call has returned after all.
func (g *callGate) released() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stuck--
	g.wait, g.retryAt = 0, time.Time{}
}

// callGates is every gate one call has to pass.
type callGates []*callGate

// admit admits the call through all gates or through none.
func (gs callGates) admit(now time.Time) (probes []bool, err error) {
	probes = make([]bool, len(gs))
	for i, g := range gs {
		if probes[i], err = g.admit(now); err != nil {
			for j := range i {
				gs[j].withdraw(probes[j])
			}
			return nil, err
		}
	}
	return probes, nil
}

// withdraw takes back an admission whose call was never made.
func (g *callGate) withdraw(probe bool) {
	if probe {
		g.mu.Lock()
		g.probing = false
		g.mu.Unlock()
	}
}

// pendingCall tracks one admitted call from its start until it has
// returned AND its caller has stopped waiting, in whichever order.
type pendingCall struct {
	m      *Manager
	gates  callGates
	probes []bool

	mu       sync.Mutex
	started  bool
	finished bool
	givenUp  bool
}

// beginCall admits a call through gates and takes a WaitGroup slot for it,
// so that Manager.Wait knows about the call even after it was abandoned.
func (m *Manager) beginCall(gates ...*callGate) (*pendingCall, error) {
	c := &pendingCall{m: m, gates: gates}
	var err error
	if c.probes, err = c.gates.admit(m.clock.Now()); err != nil {
		return nil, err
	}
	// Under m.mu with the shutdown check, for the reason goTracked gives.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rootCtx.Err() != nil {
		for i, g := range c.gates {
			g.withdraw(c.probes[i])
		}
		return nil, ErrShuttingDown
	}
	m.wg.Add(1)
	return c, nil
}

// start is called on the call's own goroutine right before the backend is
// entered. It reports false if the caller gave up before that.
func (c *pendingCall) start() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.givenUp {
		return false
	}
	c.started = true
	return true
}

// finish is called on the call's own goroutine when the backend returned
// (or panicked).
func (c *pendingCall) finish() {
	c.mu.Lock()
	c.finished = true
	late := c.givenUp
	c.mu.Unlock()
	if late {
		for _, g := range c.gates {
			g.released()
		}
	}
	c.m.wg.Done()
}

// settle is called by the caller when it stops waiting, for whatever
// reason. It reports whether the backend had returned by then.
func (c *pendingCall) settle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.finished {
		c.givenUp = true
	}
	switch {
	case c.finished:
		for i, g := range c.gates {
			g.returned(c.probes[i])
		}
	case c.started:
		// Still under c.mu, so finish cannot release what has not been
		// counted yet.
		now := c.m.clock.Now()
		for i, g := range c.gates {
			g.abandoned(now, c.probes[i])
		}
	default:
		// Never entered the backend, and start now refuses to.
		for i, g := range c.gates {
			g.withdraw(c.probes[i])
		}
		c.m.wg.Done()
	}
	return c.finished
}

// delivered is settle for a caller that has received the call's result
// directly from its goroutine, which may not have reached finish yet.
func (c *pendingCall) delivered() {
	for i, g := range c.gates {
		g.returned(c.probes[i])
	}
}

// callBackend runs call through Config.CallBackend and gates. operation
// names it for telemetry.
func callBackend[T any](ctx context.Context, m *Manager, operation string, call func() (T, error), gates ...*callGate) (T, error) {
	var zero, out T
	c, err := m.beginCall(gates...)
	if err != nil {
		return zero, err
	}
	finished := false
	err = func() error {
		// Deferred, because a panicking backend is re-raised here by
		// CallBackend.
		defer func() { finished = c.settle() }()
		return m.cfg.CallBackend(ctx, operation, func() error {
			if !c.start() {
				return context.Canceled
			}
			defer c.finish()
			var err error
			out, err = call()
			return err
		})
	}()
	if err != nil {
		return zero, err
	}
	if !finished {
		// CallBackend claims success for a call that is still running.
		return zero, context.DeadlineExceeded
	}
	return out, nil
}
