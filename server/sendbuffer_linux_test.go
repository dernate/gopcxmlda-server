package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestServer_SteadyReadersAndSilentOnes: over real connections, a client
// that reads at the rate Config.ResponseWriteTimeout asks for gets all of
// its reply, and one that reads nothing is cut off after about that
// timeout. With the send buffer the system chooses, the server learns of
// what a client has read only every 2 MB or so, and took the first for the
// second.
func TestServer_SteadyReadersAndSilentOnes(t *testing.T) {
	const (
		timeout = 2 * time.Second
		rate    = 500 << 10 // the comment asks for 480 KiB/s at this timeout
		size    = 6 << 20
	)
	for name, c := range map[string]struct{ mss, readBuffer int }{
		"loopback":                {},
		"loopback, 64 KiB buffer": {readBuffer: 64 << 10},
		"loopback, 1 MiB buffer":  {readBuffer: 1 << 20},
		"Ethernet":                {mss: 1460},
		"Ethernet, 64 KiB buffer": {mss: 1460, readBuffer: 64 << 10},
		"Ethernet, 1 MiB buffer":  {mss: 1460, readBuffer: 1 << 20},
		"small segments":          {mss: 536, readBuffer: 64 << 10},
	} {
		connect := func(t *testing.T) (net.Conn, *Server) {
			segments := func(_, _ string, rc syscall.RawConn) error {
				return rc.Control(func(fd uintptr) {
					if c.mss > 0 {
						_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_MAXSEG, c.mss)
					}
				})
			}
			r := newTestReader()
			r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", size)))
			srv, err := NewServer("", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}},
				Config{ResponseWriteTimeout: timeout})
			if err != nil {
				t.Fatal(err)
			}
			ln, err := (&net.ListenConfig{Control: segments}).Listen(context.Background(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go func() { _ = srv.Serve(ln) }()
			t.Cleanup(func() {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				_ = srv.Shutdown(ctx)
			})
			conn, err := (&net.Dialer{Control: segments}).Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if c.readBuffer > 0 {
				_ = conn.(*net.TCPConn).SetReadBuffer(c.readBuffer)
			}
			sendHTTP(t, conn, readRequestBody([]string{"Big"}))
			return conn, srv
		}
		t.Run(name+", steady", func(t *testing.T) {
			t.Parallel()
			conn, _ := connect(t)
			_ = conn.SetReadDeadline(time.Now().Add(2 * eventually))
			start, total := time.Now(), int64(0)
			paced := readerFunc(func(p []byte) (int, error) {
				// By the clock, so that a delay of this goroutine does not
				// lower the rate for good.
				due := int64(time.Since(start).Seconds()*rate) - total
				if due < rate/50 {
					time.Sleep(20 * time.Millisecond)
					due = rate / 50
				}
				n, err := conn.Read(p[:min(int64(len(p)), due)])
				total += int64(n)
				return n, err
			})
			resp, err := http.ReadResponse(bufio.NewReaderSize(paced, 64<<10), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if n, err := io.Copy(io.Discard, resp.Body); err != nil {
				t.Errorf("cut off after %d bytes and %v: %v", n, time.Since(start), err)
			}
		})
		t.Run(name+", silent", func(t *testing.T) {
			t.Parallel()
			_, srv := connect(t)
			waitFor(t, "the request has arrived", eventually, func() bool { return srv.Stats().InFlightRequests == 1 })
			start := time.Now()
			waitFor(t, "its slot is free again", eventually, func() bool { return srv.Stats().InFlightRequests == 0 })
			// By its size alone the response would have more than 190 s.
			if d := time.Since(start); d > 10*timeout {
				t.Errorf("a client that reads nothing held its slot for %v", d)
			}
		})
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
