// Command basic-server runs a minimal OPC XML-DA server on top of this
// library, backed by memorybackend's small in-memory data source. It
// demonstrates GetStatus, Browse, Read, Write, GetProperties, Subscribe,
// SubscriptionPolledRefresh, and SubscriptionCancel against real, changing
// data, and a controlled shutdown on SIGINT/SIGTERM.
//
// Run it, then in another shell:
//
//	curl -s http://localhost:8080/ -H 'Content-Type: text/xml' --data-binary @request.xml
//
// See docs/getting-started.md for example request bodies.
//
// It accepts writes and asks nobody who they are, so by default it listens
// on the loopback interface only. BASIC_SERVER_ADDR=:8080 opens it to the
// network. Before a server of yours does that, give it TLS and
// authentication as shown below, or set Config.ReadOnly.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/examples/basic-server/memorybackend"
	"github.com/dernate/gopcxmlda-server/server"
)

func main() {
	os.Exit(run())
}

// listenAddr returns the address to listen on. Only the same machine can
// reach the default.
func listenAddr() string {
	if v := os.Getenv("BASIC_SERVER_ADDR"); v != "" {
		return v
	}
	return "127.0.0.1:8080"
}

// run holds all cleanup in deferred calls and returns the process exit
// code, rather than calling os.Exit directly on an error path: os.Exit
// skips deferred functions, which would abandon be.Close()'s documented
// contract (draining the background simulator and any live WatchItems
// goroutines) on every non-happy-path exit.
func run() int {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	addr := listenAddr()

	be := memorybackend.New()
	defer be.Close()

	srv, err := server.NewServer(addr, server.Deps{
		Backend: backend.Backend{
			Status:     be,
			Reader:     be,
			Writer:     be,
			Browser:    be,
			Properties: be,
		},
		Logger: logger,
	}, server.Config{
		// Every field left out has a safe default. These are the timeouts,
		// at theirs, to show what a slow client or device can cost.
		ReadHeaderTimeout:    10 * time.Second,  // to send the headers
		BodyReadTimeout:      30 * time.Second,  // to send the request
		RequestTimeout:       30 * time.Second,  // for the backend to answer
		MaxPolledRefreshWait: 120 * time.Second, // for a long poll to wait
		ResponseWriteTimeout: 30 * time.Second,  // to go without taking any of the reply
		IdleTimeout:          120 * time.Second, // between two requests

		// ReadOnly: true, // refuse every Write
	})
	if err != nil {
		logger.Error("failed to construct server", "error", err)
		return 1
	}

	// For HTTPS, admitting only clients with a certificate of your own:
	//
	//	cert, err := tls.LoadX509KeyPair("server.crt", "server.key")
	//	...
	//	srv.TLSConfig = &tls.Config{
	//		Certificates: []tls.Certificate{cert},
	//		ClientCAs:    clientCAs, // an *x509.CertPool
	//		ClientAuth:   tls.RequireAndVerifyClientCert,
	//	}
	//
	// For any other kind of authentication, or a health endpoint, set
	// srv.Middleware; its documentation has an example.

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", addr)
		serveErr <- srv.Start()
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			logger.Error("server stopped unexpectedly", "error", err)
			return 1
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("shutdown did not complete cleanly", "error", err)
			return 1
		}
		logger.Info("shutdown complete")
	}
	return 0
}
