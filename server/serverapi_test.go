package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// serve runs srv on a loopback port until the test ends.
func serve(t *testing.T, srv *Server) (addr string, stopped <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serveOn(t, srv, ln)
}

func serveOn(t *testing.T, srv *Server, ln net.Listener) (addr string, stopped <-chan error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), eventually)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return ln.Addr().String(), done
}

// testCertificate returns a certificate for 127.0.0.1, usable by a server
// and as a client's, and the pool that trusts it.
func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	defer ts.Close()
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	return ts.TLS.Certificates[0], pool
}

func tlsConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}}
}

func tlsClientConfig(pool *x509.CertPool) *tls.Config { return &tls.Config{RootCAs: pool} }

// TestServer_TLS: over HTTPS, with a client certificate demanded, the
// server works the same, down to a long poll that Shutdown ends at once.
func TestServer_TLS(t *testing.T) {
	cert, pool := testCertificate(t)
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
	srv, err := NewServer("unused", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}},
		// Short, for the peer below that never starts the handshake, but it
		// covers the handshake of the others too, on a loaded machine.
		Config{ReadHeaderTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	// ClientAuth without a check of the purpose, as the certificate at hand
	// is a server's.
	srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert}
	addr, stopped := serve(t, srv)

	post := func(cfg *tls.Config, body string) (*http.Response, error) {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: true}, Timeout: eventually}
		return c.Post("https://"+addr+"/", "text/xml", strings.NewReader(body))
	}
	if resp, err := post(&tls.Config{RootCAs: pool}, getStatusRequestBody("c")); err == nil {
		_ = resp.Body.Close()
		t.Error("a client without a certificate got an answer")
	}
	if resp, err := http.Post("http://"+addr+"/", "text/xml", strings.NewReader(getStatusRequestBody("c"))); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("plain HTTP got status %d", resp.StatusCode)
		}
	}
	// A peer that never completes the handshake is cut off like one that
	// never completes its headers.
	idle := dialTCP(t, addr)
	_ = idle.SetReadDeadline(time.Now().Add(eventually))
	if _, err := io.ReadAll(idle); errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		t.Error("a peer that does not start the handshake is never cut off")
	}

	withCert := &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}}
	resp, err := post(withCert, subscribeRequestBody("A", "h", true))
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProtoMajor != 1 {
		t.Errorf("served over %s, want HTTP/1.1", resp.Proto)
	}
	handle := decodeResponseBody[wire.SubscribeResponse](t, resp).ServerSubHandle

	type answer struct {
		status int
		err    error
	}
	polled := make(chan answer, 1)
	go func() {
		resp, err := post(withCert, polledRefreshRequestBody(handle, time.Now().Add(time.Minute).UTC().Format(time.RFC3339), 1000, false))
		if err != nil {
			polled <- answer{err: err}
			return
		}
		_ = resp.Body.Close()
		polled <- answer{status: resp.StatusCode}
	}()
	waitFor(t, "the long poll is being served", eventually, func() bool { return srv.Stats().InFlightPolledRefresh == 1 })
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("Shutdown waited %v for the long poll", took)
	}
	if a := <-polled; a.err != nil || a.status != http.StatusOK {
		t.Errorf("the long poll ended with status %d, %v", a.status, a.err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Serve returned %v after Shutdown, want nil", err)
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func TestServer_UnusableFields(t *testing.T) {
	for name, set := range map[string]func(*Server){
		"TLSConfig":  func(s *Server) { s.TLSConfig = &tls.Config{} },
		"Middleware": func(s *Server) { s.Middleware = func(http.Handler) http.Handler { return nil } },
	} {
		srv, err := NewServer("127.0.0.1:0", Deps{Backend: amplifyingBackend()}, Config{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.handler.BeginShutdown)
		set(srv)
		if err := srv.Start(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Start with an unusable %s: %v", name, err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.Serve(ln); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Serve with an unusable %s: %v", name, err)
		}
		if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("the listener was left open: %v", err)
		}
	}
}

// bufferRecorder notes the send buffer asked for.
type bufferRecorder struct {
	net.Conn
	size chan int
}

func (c bufferRecorder) SetWriteBuffer(bytes int) error {
	c.size <- bytes
	return nil
}

type recordingListener struct {
	net.Listener
	size chan int
}

func (l recordingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return bufferRecorder{c, l.size}, err
}

// TestServer_SendBuffer: Config.ResponseWriteTimeout names the size, and
// what it guarantees was measured with it. TLS wraps the connection it has
// to be set on.
func TestServer_SendBuffer(t *testing.T) {
	cert, pool := testCertificate(t)
	for scheme, cfg := range map[string]*tls.Config{"http": nil, "https": tlsConfig(cert)} {
		ln := recordingListener{listenTCP(t), make(chan int, 10)} // first, to be closed after Shutdown
		srv := newLifecycleServer(t, "")
		srv.TLSConfig = cfg
		go func() { _ = srv.Serve(ln) }()
		if err := getsStatus(scheme+"://"+ln.Addr().String(), tlsClientConfig(pool)); err != nil {
			t.Fatal(err)
		}
		select {
		case size := <-ln.size:
			if size != 64<<10 {
				t.Errorf("%s: a send buffer of %d bytes, documented are 64 KiB", scheme, size)
			}
		default:
			t.Errorf("%s: the send buffer was not set", scheme)
		}
	}
}

// TestServer_ShutdownDeadline_ClosesConnections: a request that does not
// end, or a client that does not take its reply, must not keep its
// connection beyond the time the application gives Shutdown.
func TestServer_ShutdownDeadline_ClosesConnections(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	blocked := &blockingStatus{testStatus: newTestStatus(), gate: release}
	srv, err := NewServer("", Deps{Backend: backend.Backend{Status: blocked, Reader: newTestReader()}},
		Config{BackendTimeout: -1, StatusCacheTTL: -1})
	if err != nil {
		t.Fatal(err)
	}
	addr, stopped := serve(t, srv)
	c := dialTCP(t, addr)
	sendHTTP(t, c, getStatusRequestBody("c"))
	if !blocked.WaitEntered(eventually) {
		t.Fatal("the request did not reach the backend")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown returned %v, want the deadline", err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Serve returned %v, want nil", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := bufio.NewReader(c).ReadByte(); err == nil || isTimeout(err) {
		t.Errorf("the connection is still open after Shutdown returned: %v", err)
	}
}

type userKey struct{}

// whoCalls records the user in the context of each backend call.
type whoCalls struct {
	backend.Backend
	seen chan string
}

func (b whoCalls) note(ctx context.Context, op string) {
	user, _ := ctx.Value(userKey{}).(string)
	b.seen <- op + ":" + user
}

func (b whoCalls) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	b.note(ctx, "Read")
	return b.Reader.Read(ctx, items)
}

func (b whoCalls) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	b.note(ctx, "Write")
	return b.Writer.Write(ctx, items)
}

func (b whoCalls) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	b.note(ctx, "Browse")
	return b.Browser.Browse(ctx, req)
}

func (b whoCalls) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	b.note(ctx, "GetProperties")
	return b.Properties.GetProperties(ctx, reqs)
}

func (b whoCalls) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	b.note(ctx, "GetStatus")
	return b.Status.GetStatus(ctx)
}

// TestServer_Middleware: who a middleware authenticated is what the backend
// sees, who it did not does not get that far, and the health handler can be
// mounted beside it.
func TestServer_Middleware(t *testing.T) {
	be := whoCalls{Backend: amplifyingBackend(), seen: make(chan string, 100)}
	srv, err := NewServer("", Deps{Backend: backend.Backend{Status: be, Reader: be, Writer: be, Browser: be, Properties: be}},
		Config{StatusCacheTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	srv.Middleware = func(opc http.Handler) http.Handler {
		mux := http.NewServeMux()
		mux.HandleFunc("/opc", func(w http.ResponseWriter, r *http.Request) {
			user, _, ok := r.BasicAuth()
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			opc.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
		})
		mux.Handle("/healthz", srv.HealthHandler())
		return mux
	}
	addr, _ := serve(t, srv)
	do := func(user, body string) (int, []string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/opc", strings.NewReader(body))
		req.Header.Set("Content-Type", "text/xml")
		if user != "" {
			req.SetBasicAuth(user, "x")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		var seen []string
		for len(be.seen) > 0 {
			seen = append(seen, <-be.seen)
		}
		return resp.StatusCode, seen
	}

	if code, seen := do("", readRequestBody([]string{"A"})); code != http.StatusUnauthorized || seen != nil {
		t.Errorf("without credentials: status %d, backend calls %v", code, seen)
	}
	for _, tc := range []struct{ user, body, calls string }{
		// The state check of the first request, and of no other: the status
		// is shared, so it says nothing about who is asking.
		{"alice", readRequestBody([]string{"A"}), "GetStatus:alice Read:alice"},
		{"bob", readRequestBody([]string{"A"}), "Read:bob"},
		{"bob", writeRequestBody("A", "int", "1", false), "Write:bob"},
		{"carol", browseRequestBody(), "Browse:carol"},
		{"carol", getPropertiesRequestBody("A"), "GetProperties:carol"},
	} {
		code, seen := do(tc.user, tc.body)
		if got := strings.Join(seen, " "); code != http.StatusOK || got != tc.calls {
			t.Errorf("status %d, backend calls %q, want %q", code, got, tc.calls)
		}
	}

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("health: status %d", resp.StatusCode)
	}
}

// TestSubscriptionPolls_KeepTheSubscribersContext pins what the Middleware
// documentation says about polls: they run for whoever subscribed.
func TestSubscriptionPolls_KeepTheSubscribersContext(t *testing.T) {
	be := whoCalls{Backend: amplifyingBackend(), seen: make(chan string, 1000)}
	h := newTestHandler(t, backend.Backend{Status: be.Status, Reader: be}, Config{DefaultSamplingRate: 5 * time.Millisecond}, nil)
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(subscribeRequestBody("A", "h", true)))
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), userKey{}, "alice"))
	h.ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx))
	cancel() // the request is over, as net/http tells it
	for range 4 {
		select {
		case got := <-be.seen:
			if got != "Read:alice" {
				t.Errorf("a poll ran as %q", got)
			}
		case <-time.After(eventually):
			t.Fatal("no polls")
		}
	}
}

// TestServer_ConnectionProblemsAreLogged: net/http wrote failed handshakes to
// standard error, one line for each, where an operator who gave the server a
// Logger does not look.
func TestServer_ConnectionProblemsAreLogged(t *testing.T) {
	cert, _ := testCertificate(t)
	logger := &recordingLogger{}
	srv, err := NewServer("unused", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Logger: logger}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
	addr, _ := serve(t, srv)
	handshakes := func() (n int) {
		for _, line := range logger.Lines() {
			if strings.Contains(line, "TLS handshake error") {
				n++
			}
		}
		return n
	}
	for range 5 {
		// Reading to the end waits until the server has given up on it.
		c := dialTCP(t, addr)
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(c)
	}
	waitFor(t, "an entry", eventually, func() bool { return handshakes() > 0 })
	// Among them, a client that does not accept the certificate.
	for range 3 {
		if c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: x509.NewCertPool()}); err == nil {
			_ = c.Close()
			t.Fatal("the certificate was accepted")
		}
	}
	waitFor(t, "an entry about the certificate", eventually, func() bool { return handshakes() > 1 })
	srv.httpServer.ErrorLog.Print("http: Accept error: too many open files")
	srv.httpServer.ErrorLog.Print("http: Accept error: too many open files")
	lines := strings.Join(logger.Lines(), "\n")
	if n := handshakes(); n != 2 || strings.Count(lines, "Accept error") != 2 {
		t.Errorf("%d entries about handshakes, want one for each reason, and both others in:\n%s", n, lines)
	}
}
