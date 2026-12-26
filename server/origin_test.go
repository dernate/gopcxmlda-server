package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// browserRequest sends body to http://plant.example:8080/ with exactly the
// given headers. A nil Content-Type is what fetch sends for a Blob without
// a type: no header at all.
func browserRequest(h http.Handler, method, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://plant.example:8080/", strings.NewReader(body))
	for k, v := range header {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestCrossSiteRequests sends a Write the way browsers and OPC clients do,
// and looks at whether it reached the backend.
//
// Browsers add Sec-Fetch-Site only for destinations they consider
// trustworthy, that is https and localhost. To a server spoken to over
// plain http, which is what most plant networks have, only Origin tells
// where a request comes from.
func TestCrossSiteRequests(t *testing.T) {
	const evil = "http://evil.example"
	for name, tc := range map[string]struct {
		header  map[string]string
		cfg     Config
		written bool
	}{
		// fetch(url, {method: "POST", mode: "no-cors", body: new Blob([xml])}).
		"no-cors simple request over http": {header: map[string]string{"Origin": evil}},
		"no-cors simple request over https": {header: map[string]string{"Origin": evil,
			"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "empty"}},
		// From a sandboxed frame, or with a referrer policy hiding it.
		"opaque origin": {header: map[string]string{"Origin": "null"}},
		"another host of the same site": {header: map[string]string{"Origin": "https://www.plant.example",
			"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"}},
		"another port of the same host": {header: map[string]string{"Origin": "http://plant.example:9090"}},
		// What would follow a preflight, were it to be allowed.
		"preflighted request": {header: map[string]string{"Origin": evil, "Sec-Fetch-Site": "cross-site",
			"Sec-Fetch-Mode": "cors", "Content-Type": "text/xml", "SOAPAction": xmlda.Namespace + "Write"}},

		"same origin over http": {written: true, header: map[string]string{"Origin": "http://plant.example:8080",
			"Content-Type": "text/xml"}},
		"same origin over https": {written: true, header: map[string]string{"Origin": "https://plant.example:8080",
			"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors", "Content-Type": "text/xml"}},

		"OPC client":                       {written: true, header: map[string]string{"Content-Type": "text/xml; charset=utf-8"}},
		"OPC client, no Content-Type":      {written: true},
		"OPC client, another name for it":  {written: true, header: map[string]string{"Host": "10.1.2.3:8080"}},
		"allowed origin over http":         {written: true, cfg: Config{AllowedOrigins: []string{evil}}, header: map[string]string{"Origin": evil}},
		"allowed origin over https":        {written: true, cfg: Config{AllowedOrigins: []string{evil}}, header: map[string]string{"Origin": evil, "Sec-Fetch-Site": "cross-site"}},
		"allowed origin, spelled its way":  {written: true, cfg: Config{AllowedOrigins: []string{"HTTP://Evil.example:80"}}, header: map[string]string{"Origin": evil}},
		"another origin than the allowed":  {cfg: Config{AllowedOrigins: []string{"https://evil.example"}}, header: map[string]string{"Origin": evil}},
		"allowed origin, a form's content": {cfg: Config{AllowedOrigins: []string{evil}}, header: map[string]string{"Origin": evil, "Content-Type": "text/plain"}},

		// DNS rebinding: evil.example now resolves to this server, so the
		// request is of the same origin as far as the browser can tell.
		"rebound name":                                 {written: true, header: map[string]string{"Origin": evil, "Host": "evil.example"}},
		"rebound name, hosts are limited":              {cfg: Config{AllowedHosts: []string{"plant.example"}}, header: map[string]string{"Origin": evil, "Host": "evil.example"}},
		"allowed host on any port":                     {written: true, cfg: Config{AllowedHosts: []string{"Plant.Example"}}},
		"allowed host, in capitals":                    {written: true, cfg: Config{AllowedHosts: []string{"plant.example"}}, header: map[string]string{"Host": "PLANT.example:8080"}},
		"allowed host on its port":                     {written: true, cfg: Config{AllowedHosts: []string{"plant.example:8080"}}},
		"allowed host on another port":                 {cfg: Config{AllowedHosts: []string{"plant.example:80"}}},
		"allowed host without a port":                  {written: true, cfg: Config{AllowedHosts: []string{"plant.example"}}, header: map[string]string{"Host": "plant.example"}},
		"allowed host on port 80, which clients omit":  {written: true, cfg: Config{AllowedHosts: []string{"plant.example:80"}}, header: map[string]string{"Host": "plant.example"}},
		"allowed host on port 443, which clients omit": {written: true, cfg: Config{AllowedHosts: []string{"plant.example:443"}}, header: map[string]string{"Host": "plant.example"}},
		"allowed host on a port that no client omits":  {cfg: Config{AllowedHosts: []string{"plant.example:8080"}}, header: map[string]string{"Host": "plant.example"}},
		"allowed IPv6 address on port 80":              {written: true, cfg: Config{AllowedHosts: []string{"[::1]:80"}}, header: map[string]string{"Host": "[::1]"}},
		"allowed https origin, with its port":          {written: true, cfg: Config{AllowedOrigins: []string{"https://hmi.example:443"}}, header: map[string]string{"Origin": "https://hmi.example"}},
		"allowed http origin on port 443":              {written: true, cfg: Config{AllowedOrigins: []string{"http://hmi.example:443"}}, header: map[string]string{"Origin": "http://hmi.example:443"}},
		"allowed IPv6 address":                         {written: true, cfg: Config{AllowedHosts: []string{"[::1]"}}, header: map[string]string{"Host": "[::1]:8080"}},
	} {
		t.Run(name, func(t *testing.T) {
			be, _, r := newRWBackend(t)
			ref := backend.ItemRef{ItemName: "A"}
			r.Set(ref, xmlda.NewInt32(1))
			w := browserRequest(newTestHandler(t, be, tc.cfg, nil), http.MethodPost, writeRequestBody("A", "int", "5", false), tc.header)
			v, _ := r.values[ref].Int32()
			if written := v == 5; written != tc.written {
				t.Errorf("status %d, written: %v, want %v", w.Code, written, tc.written)
			}
			if (w.Code == http.StatusOK) != tc.written {
				t.Errorf("status %d: %s", w.Code, w.Body)
			}
		})
	}
}

// TestCrossSiteRequest_IsReported: to the operator it looks like a broken
// client or an attack, and they need to know which origin to allow.
func TestCrossSiteRequest_IsReported(t *testing.T) {
	log, metrics := &recordingLogger{}, newCauseMetrics()
	h, err := New(Deps{Backend: amplifyingBackend(), Logger: log, Metrics: metrics}, Config{AllowedHosts: []string{"plant.example"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginShutdown)
	w := browserRequest(h, http.MethodPost, getStatusRequestBody("c"), map[string]string{"Origin": "http://evil.example"})
	if w.Code != http.StatusForbidden || metrics.count("unknown:cross_origin") != 1 {
		t.Errorf("status %d, causes %v", w.Code, metrics.causes)
	}
	w = browserRequest(h, http.MethodPost, getStatusRequestBody("c"), map[string]string{"Host": "evil.example"})
	if w.Code != http.StatusForbidden || metrics.count("unknown:host_not_allowed") != 1 {
		t.Errorf("status %d, causes %v", w.Code, metrics.causes)
	}
	lines := strings.Join(log.Lines(), "\n")
	if !strings.Contains(lines, "origin http://evil.example") || !strings.Contains(lines, "host evil.example") {
		t.Errorf("the log does not name them: %s", lines)
	}
}

// TestPreflight: a browser asks before it sends a text/xml body across
// origins. Only an allowed origin gets a yes, and only it may then read
// the reply; the others get what any OPTIONS request gets.
func TestPreflight(t *testing.T) {
	const ours, evil = "https://hmi.example", "http://evil.example"
	h := newTestHandler(t, amplifyingBackend(), Config{AllowedOrigins: []string{ours}}, nil)
	ask := func(origin string) *httptest.ResponseRecorder {
		return browserRequest(h, http.MethodOptions, "", map[string]string{"Origin": origin,
			"Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "content-type,soapaction"})
	}
	w := ask(ours)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != ours ||
		w.Header().Get("Access-Control-Allow-Methods") != "POST" ||
		w.Header().Get("Access-Control-Allow-Headers") != "Content-Type, SOAPAction" {
		t.Errorf("allowed origin: status %d, %v", w.Code, w.Header())
	}
	w = ask(evil)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("other origin: status %d, %v", w.Code, w.Header())
	}

	post := func(origin string) http.Header {
		return browserRequest(h, http.MethodPost, getStatusRequestBody("c"),
			map[string]string{"Origin": origin, "Content-Type": "text/xml"}).Header()
	}
	if hd := post(ours); hd.Get("Access-Control-Allow-Origin") != ours || hd.Get("Vary") != "Origin" {
		t.Errorf("the reply is not readable for the allowed origin: %v", hd)
	}
	if hd := post(evil); hd.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("the reply is readable for another origin: %v", hd)
	}
}

func TestNew_RejectsUnusableOriginsAndHosts(t *testing.T) {
	for _, o := range []string{"", "*", "null", "hmi.example", "https://hmi.example/", "https://hmi.example/app", "https://", "https://u@hmi.example",
		"https://*.plant", "https://hmi.*", "https://*", "http://bücher.example", "https://hmi.example:*"} {
		_, err := New(Deps{Backend: amplifyingBackend()}, Config{AllowedOrigins: []string{o}})
		if err == nil || !strings.Contains(err.Error(), "AllowedOrigins") || !strings.Contains(err.Error(), strconv.Quote(o)) {
			t.Errorf("AllowedOrigins %q: error %v, want one naming the field and the entry", o, err)
		}
	}
	for _, o := range []string{"", "*", "*.example", "http://plant.example", "plant.example/x", "::1", "bücher.example"} {
		_, err := New(Deps{Backend: amplifyingBackend()}, Config{AllowedHosts: []string{o}})
		if err == nil || !strings.Contains(err.Error(), "AllowedHosts") || !strings.Contains(err.Error(), strconv.Quote(o)) {
			t.Errorf("AllowedHosts %q: error %v, want one naming the field", o, err)
		}
	}
}
