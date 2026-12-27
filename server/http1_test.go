package server

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// h2Requests is the start of an HTTP/2 connection with the given number of
// POST requests, whose client allows every response to be sent at once.
func h2Requests(requests int, body string) []byte {
	frame := func(typ, flags byte, stream uint32, payload []byte) []byte {
		b := []byte{byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)), typ, flags}
		return append(binary.BigEndian.AppendUint32(b, stream), payload...)
	}
	const unlimited = 1<<31 - 1
	out := []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	out = append(out, frame(4, 0, 0, binary.BigEndian.AppendUint32([]byte{0, 4}, unlimited))...) // SETTINGS
	out = append(out, frame(8, 0, 0, binary.BigEndian.AppendUint32(nil, unlimited-65535))...)    // WINDOW_UPDATE
	var header []byte
	for _, f := range [][2]string{{":method", "POST"}, {":scheme", "https"}, {":path", "/"}, {":authority", "x"}, {"content-type", "text/xml"}} {
		header = append(append(header, 0, byte(len(f[0]))), f[0]...)
		header = append(append(header, byte(len(f[1]))), f[1]...)
	}
	for i := range requests {
		stream := uint32(2*i + 1)
		out = append(out, frame(1, 4, stream, header)...)       // HEADERS, complete
		out = append(out, frame(0, 1, stream, []byte(body))...) // DATA, the last
	}
	return out
}

// TestServer_SilentTLSClients_ReleaseTheirSlots: over TLS, too, a client
// that takes nothing of its replies is cut off. With HTTP/2 it was not:
// net/http has no write deadline for the connection there, and a single
// connection carries requests for every slot there is.
func TestServer_SilentTLSClients_ReleaseTheirSlots(t *testing.T) {
	const slots = 20
	cert, pool := testCertificate(t)
	r := newTestReader()
	r.Set(backend.ItemRef{ItemName: "Big"}, xmlda.NewString(strings.Repeat("v", 5<<20)))
	metrics := newCauseMetrics()
	srv, err := NewServer("", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}, Metrics: metrics},
		Config{MaxConcurrentRequests: slots, ResponseWriteTimeout: time.Second, MaxBufferedBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	srv.TLSConfig = tlsConfig(cert)
	addr, _ := serve(t, srv)

	body := readRequestBody([]string{"Big"})
	for range 3 {
		raw := dialTCP(t, addr)
		_ = raw.SetReadBuffer(4096)
		c := tls.Client(raw, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", NextProtos: []string{"h2", "http/1.1"}})
		if err := c.HandshakeContext(context.Background()); err != nil {
			t.Fatal(err)
		}
		if c.ConnectionState().NegotiatedProtocol == "h2" {
			if _, err := c.Write(h2Requests(slots, body)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		sendHTTP(t, c, body)
	}
	waitFor(t, "the clients are being served", eventually, func() bool { return srv.Stats().InFlightRequests > 0 })
	waitFor(t, "their slots are free again", 25*time.Second, func() bool {
		return srv.Stats().InFlightRequests == 0 && metrics.count("Read:response_not_sent") >= 3
	})
}

// TestServer_SpeaksHTTP1Only, whatever the TLS configuration names, and a
// client that would prefer HTTP/2 gets along with that.
func TestServer_SpeaksHTTP1Only(t *testing.T) {
	cert, pool := testCertificate(t)
	h2 := &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}}
	for name, cfg := range map[string]*tls.Config{
		"nothing named": tlsConfig(cert),
		"h2 named":      h2,
		"h2 only":       {Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2"}},
		"h2 named for each client": {GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return h2, nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := NewServer("", Deps{Backend: amplifyingBackend()}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			srv.TLSConfig = cfg
			addr, _ := serve(t, srv)
			client := &http.Client{Timeout: eventually, Transport: &http.Transport{TLSClientConfig: tlsClientConfig(pool), ForceAttemptHTTP2: true}}
			defer client.CloseIdleConnections()
			resp, err := client.Post("https://"+addr+"/", "text/xml", strings.NewReader(getStatusRequestBody("c")))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 1 {
				t.Errorf("status %d over %s, want 200 over HTTP/1.1", resp.StatusCode, resp.Proto)
			}
		})
	}
	if len(h2.NextProtos) != 2 {
		t.Errorf("the application's TLS configuration was changed: %v", h2.NextProtos)
	}

	// Without TLS there is a way to start with HTTP/2 as well.
	srv, err := NewServer("", Deps{Backend: amplifyingBackend()}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := serve(t, srv)
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Timeout: eventually, Transport: &http.Transport{Protocols: &protocols}}
	if resp, err := client.Post("http://"+addr+"/", "text/xml", strings.NewReader(getStatusRequestBody("c"))); err == nil {
		_ = resp.Body.Close()
		if resp.ProtoMajor != 1 {
			t.Errorf("a plain connection was served over %s", resp.Proto)
		}
	}
}
