package server

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func newLifecycleServer(t *testing.T, addr string) *Server {
	t.Helper()
	// The limit on a request's headers bounds the TLS handshake too, and
	// its default of 10 s is soon over on a test machine that stands still.
	// None of the tests is about these limits.
	srv, err := NewServer(addr, Deps{Backend: amplifyingBackend()},
		Config{ReadHeaderTimeout: eventually, ReadTimeout: eventually})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), eventually)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return srv
}

// listenTCP returns a listener that is closed when the test ends. If a server
// is still using it then, call this before newLifecycleServer: the cleanups run
// in reverse order, and a Shutdown that finds the listener closed by somebody
// else before Serve has noticed returns the error of closing it again.
func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func wantClosed(t *testing.T, ln net.Listener) {
	t.Helper()
	if c, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		if err == nil {
			_ = c.Close()
		}
		t.Errorf("the listener was left open: %v", err)
	}
}

func getsStatus(url string, tlsCfg *tls.Config) error {
	client := &http.Client{Timeout: eventually, Transport: &http.Transport{TLSClientConfig: tlsCfg}}
	defer client.CloseIdleConnections()
	resp, err := client.Post(url, "text/xml", strings.NewReader(getStatusRequestBody("c")))
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}

// TestServer_StartsOnce: whatever was called first keeps running, and every
// other call returns an error at once that says what is wrong. The second
// Serve of a plain server used to ask for a certificate file.
func TestServer_StartsOnce(t *testing.T) {
	start := func(_ *testing.T, s *Server) error { return s.Start() }
	serveNew := func(t *testing.T, s *Server) error {
		ln := listenTCP(t)
		defer wantClosed(t, ln)
		return s.Serve(ln)
	}
	for name, second := range map[string]func(*testing.T, *Server) error{"Start": start, "Serve": serveNew} {
		t.Run("Serve, "+name, func(t *testing.T) {
			srv := newLifecycleServer(t, "127.0.0.1:0")
			ln := listenTCP(t)
			first := make(chan error, 1)
			go func() { first <- srv.Serve(ln) }()
			if err := getsStatus("http://"+ln.Addr().String(), nil); err != nil {
				t.Fatal(err)
			}
			if err := second(t, srv); !errors.Is(err, errStarted) {
				t.Errorf("while serving: %v", err)
			}
			if err := getsStatus("http://"+ln.Addr().String(), nil); err != nil {
				t.Errorf("the first call no longer serves: %v", err)
			}
			if err := srv.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := <-first; err != nil {
				t.Errorf("the first call returned %v", err)
			}
			if err := second(t, srv); !errors.Is(err, errStarted) {
				t.Errorf("after Shutdown: %v", err)
			}
		})
	}
	t.Run("concurrently", func(t *testing.T) {
		srv := newLifecycleServer(t, "127.0.0.1:0")
		const calls = 8
		results := make(chan error, calls)
		for i := range calls {
			if i%2 == 0 {
				go func() { results <- srv.Start() }()
			} else {
				ln := listenTCP(t)
				go func() { results <- srv.Serve(ln) }()
			}
		}
		for range calls - 1 {
			if err := <-results; !errors.Is(err, errStarted) {
				t.Errorf("got %v", err)
			}
		}
		if err := srv.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := <-results; err != nil {
			t.Errorf("the one that served returned %v", err)
		}
	})
}

// TestServer_ShutdownFirst: a signal can arrive before main gets to Start,
// which must then not run a server that nobody stops any more.
func TestServer_ShutdownFirst(t *testing.T) {
	busy := listenTCP(t)
	srv := newLifecycleServer(t, busy.Addr().String())
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Errorf("Start returned %v, want nil", err)
	}

	srv = newLifecycleServer(t, "")
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	ln := listenTCP(t)
	if err := srv.Serve(ln); err != nil {
		t.Errorf("Serve returned %v, want nil", err)
	}
	wantClosed(t, ln)
}

func TestServer_ConcurrentShutdown(t *testing.T) {
	srv := newLifecycleServer(t, "")
	ln := listenTCP(t)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	if err := getsStatus("http://"+ln.Addr().String(), nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), eventually)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
		})
	}
	wg.Wait()
	if err := <-served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
}

// TestServer_FailedStart_CanBeRepeated: an address in use, or a forgotten
// certificate, is something an application can wait for or correct.
func TestServer_FailedStart_CanBeRepeated(t *testing.T) {
	busy := listenTCP(t)
	srv := newLifecycleServer(t, busy.Addr().String())
	if err := srv.Start(); err == nil || errors.Is(err, errStarted) {
		t.Fatalf("Start on an address in use: %v", err)
	}
	srv.TLSConfig = &tls.Config{}
	if err := srv.Serve(listenTCP(t)); err == nil || !strings.Contains(err.Error(), "TLSConfig") {
		t.Fatalf("Serve without a certificate: %v", err)
	}
	srv.TLSConfig = nil
	_ = busy.Close()
	go func() { _ = srv.Start() }()
	waitFor(t, "it serves on the address", eventually, func() bool {
		return getsStatus("http://"+busy.Addr().String(), nil) == nil
	})
}

// TestServer_FieldsAreReadOnce: changing them later has no effect, and the
// server changes nothing in what it was given.
func TestServer_FieldsAreReadOnce(t *testing.T) {
	cert, pool := testCertificate(t)
	ln := listenTCP(t) // first, to be closed after Shutdown
	srv := newLifecycleServer(t, "")
	given := tlsConfig(cert)
	h2 := &tls.Config{NextProtos: []string{"h2"}}
	given.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if hello == nil {
			return h2, nil
		}
		return nil, nil
	}
	srv.TLSConfig = given
	go func() { _ = srv.Serve(ln) }()
	url := "https://" + ln.Addr().String()
	if err := getsStatus(url, tlsClientConfig(pool)); err != nil {
		t.Fatal(err)
	}

	if got, _ := given.GetConfigForClient(nil); got != h2 || given.NextProtos != nil {
		t.Error("the application's TLS configuration was changed")
	}
	given.Certificates, given.MinVersion = nil, 0xffff
	srv.TLSConfig = nil
	srv.Middleware = func(http.Handler) http.Handler { return http.NotFoundHandler() }
	if err := getsStatus(url, tlsClientConfig(pool)); err != nil {
		t.Errorf("after the fields were changed: %v", err)
	}
}
