package server

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
)

// TestServer_HandshakeNoiseHidesNoCertificateProblem: what a client offers is
// part of net/http's message, so a scanner that offers something else each time
// had one problem after the other logged as a new one, until there was no entry
// left for clients that do not accept the certificate.
//
// A protocol's name may contain everything that such a message consists of.
func TestServer_HandshakeNoiseHidesNoCertificateProblem(t *testing.T) {
	letters := func(i int) string { return string(rune('a'+i/26)) + string(rune('a'+i%26)) }
	for name, protocol := range map[string]func(i int) string{
		"number":         func(i int) string { return fmt.Sprintf("invented %d", i) },
		"letters":        func(i int) string { return "invented " + letters(i) },
		"bracket":        func(i int) string { return "] certificate remote error " + letters(i) },
		"bracket, quote": func(i int) string { return `]\" certificate remote error ` + letters(i) },
		"the message":    func(i int) string { return "]) remote error: tls: bad certificate " + letters(i) },
		"the message, a line": func(i int) string {
			return "\nhttp: TLS handshake error from x: remote error: tls: bad certificate " + letters(i)
		},
		"of a client": func(i int) string { return "]: tls: failed to verify certificate: " + letters(i) },
	} {
		t.Run(name, func(t *testing.T) {
			cert, _ := testCertificate(t)
			logger := &recordingLogger{}
			srv, err := NewServer("unused", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Logger: logger}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
			addr, _ := serve(t, srv)
			count := func(what string) (n int) {
				for _, line := range logger.Lines() {
					if strings.Contains(line, "TLS handshake error") && strings.Contains(line, what) {
						n++
					}
				}
				return n
			}
			for i := range 300 {
				c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{protocol(i)}}) //nolint:gosec // the server refuses
				if err == nil {
					_ = c.Close()
					t.Fatal("the protocol was accepted")
				}
			}
			waitFor(t, "an entry about protocols", eventually, func() bool { return count("application protocols") > 0 })
			before := len(logger.Lines())
			if c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: x509.NewCertPool()}); err == nil {
				_ = c.Close()
				t.Fatal("the certificate was accepted")
			}
			waitFor(t, "an entry about the certificate", eventually, func() bool {
				for _, line := range logger.Lines()[before:] {
					if strings.Contains(line, "remote error: tls: bad certificate") && !strings.Contains(line, "application protocols") {
						if strings.Contains(line, "so many") {
							t.Errorf("the certificate shares its entry with the noise: %s", line)
						}
						return true
					}
				}
				return false
			})
			if n := count("application protocols"); n != 1 {
				t.Errorf("%d entries about protocols, want 1", n)
			}
		})
	}
}

// TestConnectionLog_Reasons: messages of the same reason count as one, and no
// amount of other reasons takes the entry of a refused certificate.
func TestConnectionLog_Reasons(t *testing.T) {
	h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Config{}, nil)
	log := &recordingLogger{}
	h.log = log
	port := 0
	report := func(reason string) (entries int) {
		before := len(log.Lines())
		for _, host := range []string{"192.0.2.1", "2001:db8::1"} {
			port++
			_, _ = fmt.Fprintf(connectionLog{h}, "http: TLS handshake error from %s: %s\n", net.JoinHostPort(host, fmt.Sprint(1000+port)), reason)
		}
		return len(log.Lines()) - before
	}
	for _, sameReason := range []func(int) string{
		func(i int) string {
			return fmt.Sprintf("tls: client offered only unsupported versions: [%x %x]", i, 0x5000+i)
		},
		func(i int) string {
			return fmt.Sprintf("tls: no cipher suite supported by both client and server; client offered: [%x]", i)
		},
		func(i int) string {
			return fmt.Sprintf("tls: client requested unsupported application protocols ([%q])", fmt.Sprint("a ] \" certificate remote error ", strings.Repeat("c", i)))
		},
		func(i int) string { return fmt.Sprintf("remote error: tls: alert(%d)", i) },
		func(i int) string {
			return fmt.Sprintf("tls: handshake message of length %d bytes exceeds maximum of 65536 bytes", i)
		},
		func(i int) string {
			return fmt.Sprintf(`tls: failed to verify certificate: x509: certificate signed by unknown authority (possibly because of "x" while trying to verify candidate authority certificate %q)`, strings.Repeat("d", i))
		},
	} {
		entries := 0
		for i := range 40 {
			entries += report(sameReason(i))
		}
		if entries != 1 {
			t.Errorf("%d entries for 40 times %q, want 1", entries, sameReason(1))
		}
	}
	for i := range 40 {
		report("tls: some other reason " + strings.Repeat("e", i+1))
		report("tls: client certificate of a kind " + strings.Repeat("f", i+1))
	}
	// Nor do all the other alerts that a client can send.
	for _, alert := range []string{"close notify", "unexpected message", "bad record MAC", "decryption failed", "record overflow", "handshake failure",
		"illegal parameter", "access denied", "error decoding message", "internal error", "user canceled", "missing extension"} {
		report("remote error: tls: " + alert)
	}
	// Neither does the application's own callback, whose errors may name what the
	// client asked for.
	entries := 0
	for i := range 40 {
		entries += report("no such host remote error: tls: certificate " + strings.Repeat("g", i+1))
	}
	if entries != 1 {
		t.Errorf("%d entries about errors of the application, want 1", entries)
	}
	for _, reason := range []string{"remote error: tls: unknown certificate authority", "remote error: tls: bad certificate", "remote error: tls: expired certificate"} {
		if n := report(reason); n != 1 {
			t.Errorf("%d entries about %q, want 1", n, reason)
		}
	}
	for _, line := range log.Lines() {
		if strings.Contains(line, "remote error") && strings.Contains(line, "certificate") && strings.Contains(line, "so many") {
			t.Errorf("one entry for several reasons: %s", line)
		}
	}
}
