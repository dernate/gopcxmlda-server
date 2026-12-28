package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		func(i int) string { return fmt.Sprintf("remote error: tls: alert(%d)", 200+i) }, // those have no name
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
	// client asked for, also at the beginning.
	entries := 0
	for i := range 40 {
		entries += report("no such host remote error: tls: certificate " + strings.Repeat("g", i+1))
		entries += report("remote error: tls: certificate " + strings.Repeat("g", i+1) + ": no such host")
		entries += report("remote error: tls: bad certificate: no such host " + strings.Repeat("g", i+1))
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

// TestServer_ClientsHideNoConfigurationProblem: if a callback in TLSConfig fails,
// no client may get in, and only the log says why. Whatever clients did before
// must not have used up the entry for that.
func TestServer_ClientsHideNoConfigurationProblem(t *testing.T) {
	noise := map[string]struct{ sent, logged string }{
		"nothing":            {},
		"no hello":           {"\x16\x03\x01\x00\x04\x02\x00\x00\x00", "local error: tls: "},
		"plain HTTP":         {"GET / HTTP/1.1\r\n\r\n", "client sent an HTTP request to an HTTPS server"},
		"part of a header":   {"\x16\x03\x01", "unexpected EOF"},
		"too long a message": {"\x16\x03\x01\x00\x04\x01\xff\xff\xff", "tls: handshake message of length"},
	}
	failure := func(err error) *tls.Config {
		return &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, err }}
	}
	for config, tc := range map[string]struct {
		tls  *tls.Config
		want string
	}{
		"callback":      {failure(errors.New("open key.pem: permission denied")), "permission denied"},
		"key pair":      {failure(errors.New("tls: private key does not match public key")), "private key does not match"},
		"no key":        {failure(errors.New("tls: failed to find any PEM data in key input")), "PEM data in key input"},
		"no result":     {failure(nil), "no certificates configured"},
		"config, error": {&tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, errors.New("no config") }}, "no config"},
	} {
		for name, n := range noise {
			t.Run(config+"/"+name, func(t *testing.T) {
				logger := &recordingLogger{}
				srv, err := NewServer("unused", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Logger: logger}, Config{})
				if err != nil {
					t.Fatal(err)
				}
				srv.TLSConfig = tc.tls
				addr, _ := serve(t, srv)
				logged := func(what string) bool {
					for _, line := range logger.Lines() {
						if strings.Contains(line, "TLS handshake error") && strings.Contains(line, what) {
							return true
						}
					}
					return false
				}
				if n.sent != "" {
					sendRaw(t, addr, n.sent)
					waitFor(t, "an entry about "+n.logged, eventually, func() bool { return logged(n.logged) })
				}
				if c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}); err == nil { //nolint:gosec // the server refuses
					_ = c.Close()
					t.Fatal("the handshake succeeded")
				}
				waitFor(t, "an entry about "+tc.want, eventually, func() bool { return logged(tc.want) })
			})
		}
	}
}

// TestServer_ServerNameIsNoAlert: a callback's error may begin with the name that
// the client asks for, which can look like an alert about a certificate. It
// must not take the entries of those.
func TestServer_ServerNameIsNoAlert(t *testing.T) {
	cert, _ := testCertificate(t)
	logger := &recordingLogger{}
	srv, err := NewServer("unused", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Logger: logger}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	srv.TLSConfig = &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if hello.ServerName != "known" {
			return nil, fmt.Errorf("%s: no certificate", hello.ServerName)
		}
		return &cert, nil
	}}
	addr, _ := serve(t, srv)
	entries := func(what string) (n int) {
		for _, line := range logger.Lines() {
			if strings.Contains(line, "TLS handshake error") && strings.Contains(line, what) {
				n++
			}
		}
		return n
	}
	for i := range 40 {
		name := "remote error: tls: certificate " + strings.Repeat("a", i+1)
		if i%2 == 0 {
			name = "remote error: tls: alert(" + strings.Repeat("a", i+1)
		}
		if c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, ServerName: name}); err == nil { //nolint:gosec // the server refuses
			_ = c.Close()
			t.Fatal("the name was accepted")
		}
	}
	if c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: x509.NewCertPool(), ServerName: "known"}); err == nil {
		_ = c.Close()
		t.Fatal("the certificate was accepted")
	}
	waitFor(t, "an entry about the certificate", eventually, func() bool { return entries("remote error: tls: bad certificate") > 0 })
	if n := entries(": no certificate"); n != 1 {
		t.Errorf("%d entries about names, want 1", n)
	}
}

// TestServer_ConnectionErrorsHideNoFileError: a connection that fails and a file
// that cannot be read both give "read ...". A certificate's file can be a directory
// if it is mounted wrongly.
func TestServer_ConnectionErrorsHideNoFileError(t *testing.T) {
	for _, network := range []string{"tcp", "tcp4", "tcp6", "unix"} {
		t.Run(network, func(t *testing.T) {
			dir := t.TempDir()
			address := map[string]string{"tcp": "127.0.0.1:0", "tcp4": "127.0.0.1:0", "tcp6": "[::1]:0"}[network]
			if address == "" {
				address = filepath.Join(dir, "s")
			}
			ln, err := net.Listen(network, address)
			if err != nil {
				t.Skipf("not possible here: %v", err)
			}
			logger := &recordingLogger{}
			srv, err := NewServer("unused", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: newTestReader()}, Logger: logger},
				Config{ReadHeaderTimeout: 300 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			srv.TLSConfig = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				_, err := os.ReadFile(dir)
				return nil, err
			}}
			address, _ = serveOn(t, srv, ln)
			logged := func(what string) bool {
				for _, line := range logger.Lines() {
					if strings.Contains(line, "TLS handshake error") && strings.Contains(line, what) {
						return true
					}
				}
				return false
			}
			idle, err := net.Dial(network, address)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = idle.Close() }()
			waitFor(t, "an entry about the idle connection", eventually, func() bool { return logged("read " + network + " ") })
			waitFor(t, "an entry about the file", eventually, func() bool { // not the first time if the machine is slow
				if c, err := tls.Dial(network, address, &tls.Config{InsecureSkipVerify: true}); err == nil { //nolint:gosec // the server refuses
					_ = c.Close()
					t.Fatal("the handshake succeeded")
				}
				return logged("read " + dir)
			})
			for reason, want := range map[string]string{
				"write " + network + " a->b: broken pipe": noiseOfClients,
				"write " + dir + ": is a directory":       handshakeCallback,
			} {
				if kind, _ := handshakeReason(reason); kind != want {
					t.Errorf("%q counts as %q, want %q", reason, kind, want)
				}
			}
		})
	}
}

// sendRaw sends text on a connection of its own, and waits until the server
// has closed that.
func sendRaw(t *testing.T, addr, text string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	_ = c.(*net.TCPConn).CloseWrite()
	_ = c.SetReadDeadline(time.Now().Add(eventually))
	for buf := make([]byte, 1024); err == nil; {
		_, err = c.Read(buf)
	}
}
