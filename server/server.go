package server

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
)

// Server is an optional convenience wrapper around net/http.Server for
// applications that don't want to assemble their own: it adds the
// connection timeouts of Config and the right order for stopping.
// Applications that already have an http.Server or need control over more
// of it than the fields below can instead call New directly and mount the
// resulting Handler wherever they choose.
//
// It speaks HTTP/1.1 only, as OPC XML-DA clients do, whatever TLSConfig
// names in NextProtos. The limits of Config are made for one request at a
// time on a connection: with HTTP/2 a few connections can take up all of
// MaxConcurrentRequests, and one that no longer reads would keep them, see
// Config.ResponseWriteTimeout.
//
// The fields must be set before Start or Serve is called and not be
// changed afterwards.
type Server struct {
	// TLSConfig, if not nil, makes Start and Serve speak HTTPS. It needs a
	// certificate (Certificates, GetCertificate or GetConfigForClient). To
	// admit only clients with a certificate of their own, set ClientCAs and
	// ClientAuth; Middleware then finds it in http.Request.TLS.
	TLSConfig *tls.Config

	// Middleware, if not nil, is called once, with the Handler, and what it
	// returns serves all requests. It is the place for authentication, and
	// for a mux if this server is to answer on more than one path:
	//
	//	srv.Middleware = func(opc http.Handler) http.Handler {
	//		mux := http.NewServeMux()
	//		mux.Handle("/opcxmlda", authenticate(opc))
	//		mux.Handle("/healthz", srv.HealthHandler())
	//		return mux
	//	}
	//
	// To tell the backend who is asking, put the authenticated user into
	// the request's context (http.Request.WithContext). The context passed
	// to the backend by a request's own Read, Write, Browse and
	// GetProperties calls is derived from it, see "Identity" below.
	//
	// A middleware that wraps the http.ResponseWriter has to give the
	// wrapper an Unwrap method, or Config.BodyReadTimeout and
	// Config.ResponseWriteTimeout have no effect.
	//
	// # Identity
	//
	// Not every backend call belongs to the user whose request is being
	// served, so a backend must not take the user in the context for that
	// of every client that gets to see the result:
	//
	//   - GetStatus: its result is cached for Config.StatusCacheTTL and
	//     shared. The context is that of whichever request came first.
	//   - The polls and watches of a subscription run with the values of
	//     the context of the Subscribe request, for as long as the
	//     subscription lives, whether or not that user still has access.
	//   - SubscriptionPolledRefresh and SubscriptionCancel do not call the
	//     backend. Whoever knows the ServerSubHandle, which cannot be
	//     guessed, can use the subscription.
	Middleware func(http.Handler) http.Handler

	httpServer *http.Server
	handler    *Handler

	prepareOnce sync.Once
	prepareErr  error
}

// NewServer constructs a Server listening on addr, in the form
// http.Server.Addr takes: "127.0.0.1:8080" accepts connections from the
// same machine only, ":8080" from everywhere. It speaks plain HTTP and asks
// for no authentication unless Server.TLSConfig and Server.Middleware say
// otherwise.
func NewServer(addr string, deps Deps, cfg Config) (*Server, error) {
	h, err := New(deps, cfg)
	if err != nil {
		return nil, err
	}
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	return &Server{
		httpServer: &http.Server{
			Addr:              addr,
			Protocols:         &protocols,
			Handler:           h,
			ReadHeaderTimeout: h.cfg.ReadHeaderTimeout,
			ReadTimeout:       h.cfg.ReadTimeout,
			IdleTimeout:       h.cfg.IdleTimeout,
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				limitSendBuffer(c)
				return ctx
			},
		},
		handler: h,
	}, nil
}

// sendBuffer is the size of each connection's send buffer, in bytes.
//
// The system lets a sender continue when about a third of the buffer is
// free again. Linux makes the buffer up to 4 MiB, so the server would hear
// of what a client has read only every 1 to 2 MiB, and at 32 KiB/s that is
// longer than the default Config.ResponseWriteTimeout: a client that reads
// all the time would look like one that has stopped. The price is that a
// connection carries at most about this much per round trip, which is still
// more than 5 MB/s at 10 ms.
const sendBuffer = 64 << 10

func limitSendBuffer(c net.Conn) {
	if t, ok := c.(*tls.Conn); ok {
		c = t.NetConn()
	}
	if b, ok := c.(interface{ SetWriteBuffer(bytes int) error }); ok {
		// If it fails, slow clients need to read faster; nothing else changes.
		_ = b.SetWriteBuffer(sendBuffer)
	}
}

// Handler returns the underlying http.Handler, without Middleware.
func (s *Server) Handler() http.Handler { return s.handler }

// HealthHandler returns a handler for liveness and readiness probes, see
// Handler.HealthHandler. The Server does not serve it by itself; mount it
// in Middleware or on a listener of its own.
func (s *Server) HealthHandler() http.Handler { return s.handler.HealthHandler() }

// Stats returns a snapshot of the server's live state.
func (s *Server) Stats() Stats { return s.handler.Stats() }

// Start listens on the address given to NewServer and blocks until the
// server stops (typically via Shutdown) or a listener error occurs. A
// graceful Shutdown is reported as a nil error, not http.ErrServerClosed;
// Start then returns at once, while Shutdown may still be waiting for
// requests to finish.
func (s *Server) Start() error {
	if err := s.prepare(); err != nil {
		return err
	}
	if s.httpServer.TLSConfig != nil {
		return closedIsNil(s.httpServer.ListenAndServeTLS("", ""))
	}
	return closedIsNil(s.httpServer.ListenAndServe())
}

// Serve is Start on a listener the caller created, such as one on a port
// chosen by the system or one passed on by a service manager. The address
// given to NewServer is not used. If TLSConfig is set, ln must be a plain
// listener, not one of crypto/tls. Serve closes ln.
func (s *Server) Serve(ln net.Listener) error {
	if err := s.prepare(); err != nil {
		_ = ln.Close()
		return err
	}
	if s.httpServer.TLSConfig != nil {
		return closedIsNil(s.httpServer.ServeTLS(ln, "", ""))
	}
	return closedIsNil(s.httpServer.Serve(ln))
}

// prepare applies the exported fields.
func (s *Server) prepare() error {
	s.prepareOnce.Do(func() {
		if c := s.TLSConfig; c != nil {
			if len(c.Certificates) == 0 && c.GetCertificate == nil && c.GetConfigForClient == nil {
				s.prepareErr = errors.New("server: Server.TLSConfig has no certificate")
				return
			}
			s.httpServer.TLSConfig = http1Config(c)
		}
		if s.Middleware != nil {
			s.httpServer.Handler = s.Middleware(s.handler)
			if s.httpServer.Handler == nil {
				// net/http would serve http.DefaultServeMux.
				s.prepareErr = errors.New("server: Server.Middleware returned no handler")
			}
		}
	})
	return s.prepareErr
}

// http1Config returns a copy of c that never agrees on HTTP/2 with a client.
// For c itself, net/http sees to that (http.Server.Protocols), but not for
// what GetConfigForClient returns: a client would be told that it can speak
// HTTP/2 and then be disconnected.
func http1Config(c *tls.Config) *tls.Config {
	c = c.Clone()
	if choose := c.GetConfigForClient; choose != nil {
		c.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			chosen, err := choose(hello)
			if err != nil || chosen == nil || !slices.Contains(chosen.NextProtos, "h2") {
				return chosen, err
			}
			chosen = chosen.Clone()
			chosen.NextProtos = append(slices.DeleteFunc(slices.Clone(chosen.NextProtos),
				func(p string) bool { return p == "h2" || p == "http/1.1" }), "http/1.1")
			return chosen, nil
		}
	}
	return c
}

func closedIsNil(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully stops the server. Ordering matters: subscriptions
// are cancelled first — unblocking every in-flight SubscriptionPolledRefresh
// call immediately — before http.Server.Shutdown starts waiting for
// in-flight handlers, so shutdown does not hang for the duration of a
// client's requested Hold+Wait window. See
// docs/architecture/subscription-model.md.
//
// When ctx ends first, the connections still open are closed, whatever is
// happening on them, and the error is that of ctx.
func (s *Server) Shutdown(ctx context.Context) error {
	s.handler.BeginShutdown()
	httpErr := s.httpServer.Shutdown(ctx)
	if httpErr != nil {
		// It has given up waiting and left the connections as they are. The
		// error of closing them adds nothing.
		_ = s.httpServer.Close()
	}
	subErr := s.handler.subs.Wait(ctx)
	return errors.Join(httpErr, subErr)
}
