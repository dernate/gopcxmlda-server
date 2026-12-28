package dockerintegration

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
)

// startAttempts bounds how often retryPortCollision tries to start the same
// thing.
const startAttempts = 5

var takenPort = regexp.MustCompile(`:(\d+): bind: address already in use`)

// startContainer is testcontainers.GenericContainer, retried on a port
// collision.
func startContainer(t *testing.T, ctx context.Context, req testcontainers.GenericContainerRequest) (testcontainers.Container, error) {
	t.Helper()
	return retryPortCollision(t,
		func() (testcontainers.Container, error) { return testcontainers.GenericContainer(ctx, req) },
		func(c testcontainers.Container) error { return testcontainers.TerminateContainer(c) })
}

// retryPortCollision runs start, and runs it again if it failed only because
// the host port Docker chose to publish was already taken. Rootless Docker
// hands out ports in sequence without seeing what other processes on the host
// listen on, and does not try the next one itself. Any other error is returned
// at once.
//
// The collision can also hit the reaper that testcontainers starts along with
// the first container or network. discard is given what a failed attempt left
// behind, which may be nothing.
func retryPortCollision[T any](t *testing.T, start func() (T, error), discard func(T) error) (T, error) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		got, err := start()
		if err == nil ||
			!strings.Contains(err.Error(), "driver failed programming external connectivity") ||
			!strings.Contains(err.Error(), "address already in use") {
			return got, err
		}
		port := "unknown"
		if m := takenPort.FindStringSubmatch(err.Error()); m != nil {
			port = m[1]
		}
		t.Logf("PORT COLLISION: start attempt %d of %d failed, host port %s is already in use: %v",
			attempt, startAttempts, port, err)
		if derr := discard(got); derr != nil {
			t.Logf("PORT COLLISION: removing what attempt %d left behind: %v", attempt, derr)
		}
		if attempt == startAttempts {
			return got, err
		}
	}
}
