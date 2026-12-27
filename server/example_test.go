package server_test

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/examples/basic-server/memorybackend"
	"github.com/dernate/gopcxmlda-server/server"
)

func demoDeps(be *memorybackend.Backend) server.Deps {
	return server.Deps{Backend: backend.Backend{Status: be, Reader: be, Writer: be, Browser: be, Properties: be}}
}

// A server for HTTPS that only admits clients with a certificate.
func ExampleServer_https() {
	be := memorybackend.New()
	defer be.Close()
	srv, err := server.NewServer(":8443", demoDeps(be), server.Config{})
	if err != nil {
		log.Fatal(err)
	}
	cert, err := tls.LoadX509KeyPair("server.crt", "server.key")
	if err != nil {
		log.Fatal(err)
	}
	srv.TLSConfig = &tls.Config{
		Certificates: []tls.Certificate{cert},
		// ClientCAs:  the authorities that issue the clients' certificates,
		// ClientAuth: tls.RequireAndVerifyClientCert,
	}
	log.Fatal(srv.Start())
}

type userKey struct{}

// authenticate is a stand-in for the application's own: it knows one user,
// and passes on who it is in the context, where the backend finds it.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "operator" || password != "secret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="opc"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
	})
}

// Authentication in front of the OPC endpoint, a health endpoint beside it,
// and a port chosen by the system.
func ExampleServer_middleware() {
	be := memorybackend.New()
	defer be.Close()
	srv, err := server.NewServer("", demoDeps(be), server.Config{})
	if err != nil {
		log.Fatal(err)
	}
	srv.Middleware = func(opc http.Handler) http.Handler {
		mux := http.NewServeMux()
		mux.Handle("/opcxmlda", authenticate(opc))
		mux.Handle("/healthz", srv.HealthHandler())
		return mux
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()

	url := "http://" + ln.Addr().String()
	if resp, err := http.Post(url+"/opcxmlda", "text/xml", strings.NewReader("<Envelope/>")); err == nil {
		_ = resp.Body.Close()
		fmt.Println("no password:", resp.StatusCode)
	}
	if resp, err := http.Get(url + "/healthz"); err == nil {
		_ = resp.Body.Close()
		fmt.Println("health:", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fmt.Println("shutdown:", srv.Shutdown(ctx), <-stopped)
	// Output:
	// no password: 401
	// health: 200
	// shutdown: <nil> <nil>
}
