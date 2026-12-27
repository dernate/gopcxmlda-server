// Package logtest has a logger for tests that finds subscription handles in
// what is logged. Whoever knows a ServerSubHandle can read and cancel the
// subscription, so logs may only have the beginning of one.
package logtest

import (
	"fmt"
	"os"
	"regexp"
	"sync"
	"testing"
)

// handle matches a ServerSubHandle: 16 random bytes in hexadecimal.
var handle = regexp.MustCompile("[0-9a-f]{32}")

var (
	mu    sync.Mutex
	leaks []string
)

// Logger is a telemetry.Logger that remembers entries with a whole handle.
// All levels are watched, also those most applications switch off.
type Logger struct{}

func (Logger) Debug(msg string, args ...any) { check(msg, args) }
func (Logger) Info(msg string, args ...any)  { check(msg, args) }
func (Logger) Warn(msg string, args ...any)  { check(msg, args) }
func (Logger) Error(msg string, args ...any) { check(msg, args) }

func check(msg string, args []any) {
	line := fmt.Sprintln(append([]any{msg}, args...)...)
	if handle.MatchString(line) {
		mu.Lock()
		defer mu.Unlock()
		leaks = append(leaks, line)
	}
}

// Main is for a package's TestMain. It runs the tests, which fail if any
// Logger was given a whole handle, whichever test it was.
func Main(m *testing.M) {
	code := m.Run()
	mu.Lock()
	defer mu.Unlock()
	if len(leaks) > 0 {
		fmt.Printf("FAIL: %d log entries with a whole ServerSubHandle, use Handle.Short. The first: %s", len(leaks), leaks[0])
		code = max(code, 1)
	}
	os.Exit(code)
}
