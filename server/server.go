package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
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
// A Server serves once: one call of Start or Serve, on one listener, until
// Shutdown. That call reads the fields below; changing them later has no
// effect, and doing so while it is being made is a data race. To serve on
// several listeners, use several http.Servers with the one Handler.
type Server struct {
	// TLSConfig, if not nil, makes Start and Serve speak HTTPS. It needs a
	// certificate (Certificates, GetCertificate or GetConfigForClient). To
	// admit only clients with a certificate of their own, set ClientCAs and
	// ClientAuth; Middleware then finds it in http.Request.TLS.
	TLSConfig *tls.Config

	// Middleware, if not nil, is called when the server starts, with the
	// Handler, and what it returns serves all requests. It is the place for authentication, and
	// for a mux if this server is to answer on more than one path:
	//
	//	srv.Middleware = func(opc http.Handler) http.Handler {
	//		mux := http.NewServeMux()
	//		mux.Handle("/opcxmlda", authenticate(opc))
	//		mux.Handle("/healthz", srv.HealthHandler())
	//		return mux
	//	}
	//
	// The preflight of a browser (an OPTIONS request, see
	// Config.AllowedOrigins) never carries credentials, so authenticate has
	// to let it pass if web pages of other origins are to use the server.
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

	mu      sync.Mutex
	started bool // guarded by mu
}

// errStarted is returned by every call of Start and Serve but the first.
var errStarted = errors.New("server: Start or Serve has been called before; a Server serves only once")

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
			ErrorLog:          log.New(connectionLog{h}, "", 0),
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				limitSendBuffer(c)
				return ctx
			},
		},
		handler: h,
	}, nil
}

// connectionLog passes on what net/http reports about connections, which
// would go to standard error. Failed TLS handshakes are limited: every port
// scan and every health check that only connects causes one. They are told
// apart by the reason (handshakeReason).
type connectionLog struct{ h *Handler }

func (l connectionLog) Write(p []byte) (int, error) {
	const msg = "net/http reports a problem with a connection"
	text := strings.TrimSpace(string(p))
	rest, ok := strings.CutPrefix(text, "http: TLS handshake error from ")
	if !ok {
		l.h.log.Warn(msg, "problem", text)
		return len(p), nil
	}
	_, reason, _ := strings.Cut(rest, ": ") // the address has a colon, but no space
	kind, subject := handshakeReason(reason)
	l.h.logItemProblem(l.h.log.Warn, kind, subject, msg, "problem", text)
	return len(p), nil
}

const (
	noiseOfClients    = "TLS handshake"
	certificateServer = "TLS handshake, certificate of the server"
	certificateClient = "TLS handshake, certificate of a client"
	handshakeConfig   = "TLS handshake, configuration"
	handshakeCallback = "TLS handshake, callback"
	otherHandshake    = "TLS handshake, other"
)

// handshakeReasons are the beginnings of reasons for a failed handshake, of
// which the first that fits counts.
//
// What only the operator can cause has kinds of its own: often no client gets in
// then, and nothing but the log says why. Those reasons also come from a callback
// that loads the certificate. Whatever is not known belongs to a callback, so
// that all a client can cause has to be listed.
var handshakeReasons = []struct{ start, kind string }{
	{"EOF", noiseOfClients},
	{"unexpected EOF", noiseOfClients},
	// With the network, since a file that a callback cannot read gives "read /...".
	{"read tcp ", noiseOfClients},
	{"read tcp4 ", noiseOfClients},
	{"read tcp6 ", noiseOfClients},
	{"read unix ", noiseOfClients},
	{"write tcp ", noiseOfClients},
	{"write tcp4 ", noiseOfClients},
	{"write tcp6 ", noiseOfClients},
	{"write unix ", noiseOfClients},
	{"local error: ", noiseOfClients}, // the server's alert about a message
	{"client sent an HTTP request to an HTTPS server", noiseOfClients},
	{"tls: first record does not look like a TLS handshake", noiseOfClients},
	{"tls: client requested unsupported application protocols", noiseOfClients},
	{"tls: client offered only unsupported versions", noiseOfClients},
	{"tls: no cipher suite supported by both client and server", noiseOfClients},
	{"tls: failed to verify certificate: x509: certificate signed by unknown authority", certificateClient},
	{"tls: failed to verify certificate: x509: certificate has expired or is not yet valid", certificateClient},
	{"tls: failed to verify certificate", certificateClient},
	{"tls: failed to parse client certificate", certificateClient},
	{"tls: invalid signature by the client certificate", certificateClient},
	{"tls: client certificate", certificateClient},
	{"tls: client sent certificate", certificateClient},
	{"tls: client didn't provide a certificate", certificateClient},
	{"tls: no certificates configured", handshakeConfig},
	{"tls: failed to find ", handshakeConfig},
	{"tls: found ", handshakeConfig},
	{"tls: private key ", handshakeConfig},
	{"tls: failed to parse private key", handshakeConfig},
	{"tls: certificate private key ", handshakeConfig},
	{"tls: unsupported certificate", handshakeConfig},
	{"tls: failed to sign ", handshakeConfig},
	{"tls: invalid EncryptedClientHelloKey", handshakeConfig},
	{"tls: CurvePreferences ", handshakeConfig},
	{"tls: ", otherHandshake},
	{"", handshakeCallback},
}

// alertsOfClients has the reasons that are an alert which the client has sent,
// with what handshakeReason returns for them. Ten alerts are about certificates.
var alertsOfClients = func() map[string][2]string {
	reasons := map[string][2]string{}
	for i := range 256 {
		reason := "remote error: " + tls.AlertError(i).Error()
		switch {
		case strings.Contains(reason, "alert("): // it has no name
			reasons[reason] = [2]string{noiseOfClients, "remote error: tls: alert"}
		case strings.Contains(reason, "certificate"):
			reasons[reason] = [2]string{certificateServer, reason}
		default:
			reasons[reason] = [2]string{noiseOfClients, reason}
		}
	}
	return reasons
}()

// handshakeReason returns what a reason counts as in the log: a kind and a
// subject of repeated.Events. Those about a certificate are kinds by
// themselves, so that nothing else a client can cause hides that clients do not
// accept the server's, or that theirs is not accepted.
//
// Clients can make up much of a reason, such as the protocols they offer or the
// names in their certificate, and a callback's error may even begin with the name
// they ask for. So an alert has to be one as a whole, and of everything else only
// the beginning counts, up to where that is fixed. Neither result ever has any
// text but that of this function or an alert's name in crypto/tls.
func handshakeReason(reason string) (kind, subject string) {
	if alert, ok := alertsOfClients[reason]; ok {
		return alert[0], alert[1]
	}
	for _, r := range handshakeReasons {
		if strings.HasPrefix(reason, r.start) {
			return r.kind, r.start
		}
	}
	return handshakeCallback, ""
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
// requests to finish. If Shutdown was called first, Start returns nil
// without listening.
//
// A call after or beside another one of Start or Serve returns an error and
// does nothing to the server that runs. Only if the earlier call failed
// before it served, because the address was in use or a field unusable, can
// it be repeated.
func (s *Server) Start() error {
	return s.serve(func() (net.Listener, error) {
		addr := s.httpServer.Addr
		if addr == "" {
			// What net/http makes of it.
			addr = ":http"
			if s.TLSConfig != nil {
				addr = ":https"
			}
		}
		return (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	})
}

// Serve is Start on a listener the caller created, such as one on a port
// chosen by the system or one passed on by a service manager. The address
// given to NewServer is not used. If TLSConfig is set, ln must be a plain
// listener, not one of crypto/tls. Serve closes ln, also when it returns an
// error.
func (s *Server) Serve(ln net.Listener) error {
	defer func() { _ = ln.Close() }()
	return s.serve(func() (net.Listener, error) { return ln, nil })
}

func (s *Server) serve(listen func() (net.Listener, error)) error {
	useTLS, ln, err := s.begin(listen)
	if err != nil {
		return closedIsNil(err)
	}
	// Not by httpServer.TLSConfig: net/http may set that itself.
	if useTLS {
		return closedIsNil(s.httpServer.ServeTLS(ln, "", ""))
	}
	return closedIsNil(s.httpServer.Serve(ln))
}

// begin makes the one start a Server has: it applies the exported fields
// and listens. The start is not used up if that fails.
func (s *Server) begin(listen func() (net.Listener, error)) (useTLS bool, ln net.Listener, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return false, nil, errStarted
	}
	if s.handler.shuttingDown.Load() {
		s.started = true
		return false, nil, http.ErrServerClosed
	}
	var tlsConfig *tls.Config
	if c := s.TLSConfig; c != nil {
		if len(c.Certificates) == 0 && c.GetCertificate == nil && c.GetConfigForClient == nil {
			return false, nil, errors.New("server: Server.TLSConfig has no certificate")
		}
		tlsConfig = http1Config(c)
	}
	var handler http.Handler = s.handler
	if s.Middleware != nil {
		if handler = s.Middleware(s.handler); handler == nil {
			// net/http would serve http.DefaultServeMux.
			return false, nil, errors.New("server: Server.Middleware returned no handler")
		}
	}
	if ln, err = listen(); err != nil {
		return false, nil, err
	}
	s.httpServer.TLSConfig, s.httpServer.Handler = tlsConfig, handler
	s.started = true
	return tlsConfig != nil, ln, nil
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
// docs/architecture/architecture.md.
//
// Requests that wait for a slot of Config.MaxConcurrentBackendCalls fail at
// once; those inside the backend are waited for.
//
// It may be called more than once, also concurrently. A Server that was
// shut down cannot be started again.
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
	subErr := s.handler.wait(ctx)
	return errors.Join(httpErr, subErr)
}
