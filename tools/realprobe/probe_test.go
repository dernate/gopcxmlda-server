package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// What must not get into a result.
const (
	testHost   = "plcgw7.kesselhaus.example"
	testItem   = "Kesselhaus/Linie1/Füllstand&Alarm"
	testPath   = "OPC.Werk3.Süd"
	testAnalog = "KH.TT4711.PV"
	testString = "KH.Rezeptname"
	testUser   = "anlagenfahrer"
	testPass   = "geheim-4711"
	testToken  = "token-abcdef-998877"
	testVendor = "Musterfirma Leitsysteme GmbH"
	testIP     = "10.47.11.8"
)

// plant is a server with canned replies that gives away as much as it can.
type plant struct {
	mu     sync.Mutex
	ops    []string // operation of every request, in order
	bodies []string
	active map[string]bool
	made   int
	hook   func(op string) // called before the reply
	reply  func(op, body string) (status int, contentType, answer string, handled bool)
}

var reOp = regexp.MustCompile(`<(GetStatus|Read|Write|Subscribe|SubscriptionPolledRefresh|SubscriptionCancel|Browse|GetProperties|NoSuchOperation)[ />]`)

func soapReply(body string) string {
	return `<?xml version="1.0" encoding="utf-8"?><!-- built by ` + testVendor + ` on ` + testIP + ` -->` +
		`<s:Envelope xmlns:s="` + nsSOAP11 + `" xmlns:xsi="` + nsXSI + `" xmlns:xsd="` + nsXSD + `" xmlns:musterfirma="http://musterfirma.example/opc">` +
		`<s:Header><musterfirma:Node>` + testHost + `</musterfirma:Node></s:Header><s:Body>` + body + `</s:Body></s:Envelope>`
}

const replyBase = `RcvTime="2026-01-02T03:04:05.0000001+01:00" ReplyTime="2026-01-02T03:04:05.5+01:00" ServerState="running" RevisedLocaleID="de"`

func attrValue(body, name string) string {
	if m := regexp.MustCompile(`\s` + name + `="([^"]*)"`).FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func (p *plant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	op := "none"
	if m := reOp.FindStringSubmatch(body); m != nil {
		op = m[1]
	}
	p.mu.Lock()
	p.ops = append(p.ops, op)
	p.bodies = append(p.bodies, body)
	hook := p.hook
	p.mu.Unlock()
	if hook != nil {
		hook(op)
	}
	w.Header().Set("Server", testVendor+"/3.1")
	w.Header().Set("X-Powered-By", testVendor)
	w.Header().Set("Set-Cookie", "session="+testToken)
	if p.reply != nil {
		if status, ct, answer, ok := p.reply(op, body); ok {
			w.Header().Set("Content-Type", ct)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
			return
		}
	}
	status, answer := http.StatusOK, ""
	item := attrValue(body, "ItemName")
	fault := func(code, text string) {
		status = http.StatusInternalServerError
		answer = `<s:Fault><faultcode xmlns:q="` + nsOPC + `">q:` + code + `</faultcode><faultstring>` + text +
			`</faultstring><faultactor>http://` + testHost + `/opc</faultactor><detail><musterfirma:trace>` + testItem[:5] + testHost + `</musterfirma:trace>at ` + testIP + `</detail></s:Fault>`
	}
	switch op {
	case "GetStatus":
		answer = `<GetStatusResponse xmlns="` + nsOPC + `"><GetStatusResult ` + replyBase + `/><Status StartTime="2026-01-01T00:00:00" ProductVersion="7.3.2211">` +
			`<StatusInfo>Lizenz von ` + testVendor + `</StatusInfo><VendorInfo>` + testVendor + `</VendorInfo><SupportedLocaleIDs>de</SupportedLocaleIDs></Status></GetStatusResponse>`
	case "Read":
		switch {
		case strings.Contains(body, "realprobe-no-such-item") && !strings.Contains(body, "h2"):
			answer = `<ReadResponse xmlns="` + nsOPC + `" xmlns:o="` + nsOPC + `"><ReadResult ` + replyBase + `/><RItemList><Items ClientItemHandle="h1" ItemName="` + item + `" ResultID="o:E_UNKNOWNITEMNAME">` +
				`<DiagnosticInfo>looked for ` + item + ` on ` + testIP + `</DiagnosticInfo></Items></RItemList><Errors ID="o:E_UNKNOWNITEMNAME"><Text>Unbekannt auf ` + testHost + `</Text></Errors></ReadResponse>`
		case strings.Contains(body, "<ItemList/>"):
			fault("E_FAIL", "Musterfirma.Opc.Server: E_FAIL for "+strings.ReplaceAll(testItem, "&", "&amp;")+" at \\\\"+testHost+"\\share, client fe80::1:2%eth0 "+testIP+"\n   at Musterfirma.Opc.Read(String "+testAnalog+")")
		default:
			answer = `<ReadResponse xmlns="` + nsOPC + `"><ReadResult ` + replyBase + `/><RItemList>` +
				`<Items ItemPath="` + attrValue(body, "ItemPath") + `" ItemName="` + item + `" ClientItemHandle="h1" Timestamp="2026-01-02T03:04:05+01:00"><Value xsi:type="xsd:double">1.25E+02</Value><Quality QualityField="good"/></Items>` +
				`<Items ClientItemHandle="h2" ItemName="` + testAnalog + `"><Value xsi:type="xsd:string">see http://` + testHost + `/x or ` + testIP + `</Value></Items>` +
				`<Items ClientItemHandle="h3"><Value xsi:nil="true"/></Items></RItemList></ReadResponse>`
		}
	case "Subscribe":
		handle := ""
		p.mu.Lock()
		if !strings.Contains(body, "realprobe-no-such-item") && strings.Contains(body, "<Items") {
			p.made++
			handle = fmt.Sprintf("%s#sub-%d", testHost, p.made)
			p.active[handle] = true
		}
		p.mu.Unlock()
		answer = `<SubscribeResponse xmlns="` + nsOPC + `" ServerSubHandle="` + handle + `"><SubscribeResult ` + replyBase + `/><RItemList RevisedSamplingRate="750"><Items RevisedSamplingRate="250"><ItemValue ClientItemHandle="h1" ItemName="` + item + `"/></Items></RItemList></SubscribeResponse>`
	case "SubscriptionPolledRefresh":
		if strings.Contains(body, "realprobe-no-such-handle") {
			fault("E_NOSUBSCRIPTION", "no subscription")
			break
		}
		answer = `<SubscriptionPolledRefreshResponse xmlns="` + nsOPC + `"><SubscriptionPolledRefreshResult ` + replyBase + `/></SubscriptionPolledRefreshResponse>`
	case "SubscriptionCancel":
		p.mu.Lock()
		delete(p.active, attrValue(body, "ServerSubHandle"))
		p.mu.Unlock()
		answer = `<SubscriptionCancelResponse xmlns="` + nsOPC + `"/>`
	case "Browse":
		for i := 1; i <= 8; i++ {
			answer += fmt.Sprintf(`<Elements Name="Trafo%d" ItemName="KH.Trafo%d" IsItem="true" HasChildren="false"/>`, i, i)
		}
		answer = `<BrowseResponse xmlns="` + nsOPC + `" MoreElements="true" ContinuationPoint="after KH.Trafo8"><BrowseResult ` + replyBase + `/>` + answer + `</BrowseResponse>`
	case "GetProperties":
		answer = `<GetPropertiesResponse xmlns="` + nsOPC + `"><GetPropertiesResult ` + replyBase + `/><PropertyLists ItemName="` + item + `"><Properties Name="description" Description="` + testVendor + `"><Value xsi:type="xsd:string">Trafo im Keller</Value></Properties>` +
			`<Properties Name="musterfirma:Bausteinadresse"><Value xsi:type="xsd:string">DB47</Value></Properties><Properties Name="Trafostufe"/></PropertyLists></GetPropertiesResponse>`
	case "Write":
		answer = `<WriteResponse xmlns="` + nsOPC + `"/>`
	default:
		fault("E_NOTSUPPORTED", "not supported")
	}
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, soapReply(answer))
}

// newProbe starts the plant and returns an engine that reaches it under a
// host name of its own.
func newProbe(t *testing.T, p *plant, change func(*config)) *engine {
	t.Helper()
	p.active = map[string]bool{}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	u, err := url.Parse("http://" + testHost + ":8042/werk3/opcxml")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{url: u, user: testUser, password: testPass, headerName: "X-Api-Key", header: testToken,
		timeout: 5 * time.Second, maxRequests: defaultRequests, allowed: map[string]bool{}, skip: map[string]bool{},
		items: map[string]itemRef{roleItem: {testItem, testPath}, roleAnalog: {testAnalog, ""}, roleString: {testString, ""}, roleWriteOnly: {"KH.Quittierung", ""}},
		extra: []itemRef{{Name: "KH.Schichtbeginn"}},
		log:   func(string, ...any) {}}
	if change != nil {
		change(&cfg)
	}
	e := newEngine(cfg)
	e.client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return e
}

func save(t *testing.T, e *engine, planned int) (*report, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "realprobe-result-test")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &report{engine: e, started: time.Now(), planned: planned, flags: map[string]any{}}
	if err := r.write(dir); err != nil {
		t.Fatal(err)
	}
	return r, dir
}

func readFile(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResultHoldsNothingItMustNot(t *testing.T) {
	p := &plant{}
	p.reply = func(op, body string) (int, string, string, bool) {
		if strings.Contains(body, nsSOAP12) { // An error page, as IIS writes it.
			return 415, "text/html", `<html><title>Error on ` + testHost + `</title><body>` + testVendor + ` C:\inetpub\` + testUser + `</body></html>`, true
		}
		return 0, "", "", false
	}
	e := newProbe(t, p, func(c *config) { c.allowed["write-unknown-item"] = true; c.allowed["ping-cases"] = true })
	plan := e.plan()
	e.run(context.Background(), plan)
	if e.stopped != "" {
		t.Fatalf("stopped: %s", e.stopped)
	}
	r, dir := save(t, e, len(plan))
	found, _, err := r.leaks(dir)
	if err != nil || len(found) > 0 {
		t.Errorf("the probe's own check finds %v (%v)", found, err)
	}
	zipped, err := pack(dir)
	if err != nil {
		t.Fatal(err)
	}

	texts := map[string]string{}
	names, err := files(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		texts[n] = readFile(t, dir, n)
	}
	z, err := zip.OpenReader(zipped)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = z.Close() }()
	if len(z.File) != len(names) {
		t.Errorf("the zip has %d files, the directory %d", len(z.File), len(names))
	}
	for _, f := range z.File {
		in, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(in)
		if err != nil {
			t.Fatal(err)
		}
		texts["zip:"+f.Name] = string(b)
	}

	forbidden := []string{testHost, "plcgw7", "kesselhaus", "8042", "werk3", "Füllstand", "Linie1", "Süd", testAnalog, "TT4711",
		testString, "KH.", "Quittierung", "Schichtbeginn", testUser, testPass, testToken, "YW5sYWdlbmZhaHJlcjp", "Authorization",
		"X-Api-Key", testVendor, "Musterfirma", "Leitsysteme", "7.3.2211", "10.47", "127.0.0.1", "fe80", "Trafo", "Bausteinadresse",
		"Keller", "DB47", "#sub-", "inetpub", e.real.invented, e.real.bogusHandle}
	for name, text := range texts {
		for _, s := range forbidden {
			for _, form := range []string{text, unescape(text)} {
				if strings.Contains(strings.ToLower(form), strings.ToLower(s)) {
					t.Errorf("%s holds %q", name, s)
				}
			}
		}
	}

	// The form of the answers must have survived all that.
	for file, wants := range map[string][]string{
		"cases/D01.request.xml":  {`<Items ItemName="INVENTED-ITEM" ClientItemHandle="h1"/>`},
		"cases/D05.request.xml":  {`<Items ItemPath="PATH1" ItemName="ITEM1" ClientItemHandle="h1"/>`},
		"cases/D05.response.txt": {`ItemPath="PATH1" ItemName="ITEM1"`, `Timestamp="2026-01-02T03:04:05+01:00"`, `<Value xsi:type="xsd:double">1.25E+02</Value>`, `<Value xsi:nil="true"/>`, "Server: present [withheld]"},
		"cases/D02.response.txt": {"HTTP/1.1 500 Internal Server Error", "q:E_FAIL</faultcode>"},
		"cases/E01.response.txt": {`ServerSubHandle="HANDLE1"`},
		"cases/F01.response.txt": {`ContinuationPoint="CONTINUATION1"`, `Name="NODENAME1" ItemName="OTHERITEM1" IsItem="true"`, "further element withheld"},
		"cases/F02.request.xml":  {`ContinuationPoint="CONTINUATION1"`},
		"cases/F06.response.txt": {`Name="description"`, `Name="vendorns1:VENDORPROPERTY1"`, `Name="VENDORPROPERTY2"`, "xxxxx xx xxxxxx"},
		"cases/C01.response.txt": {"[body withheld"},
		".gitignore":             {"*"},
	} {
		text := readFile(t, dir, file)
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %q:\n%s", file, w, text)
			}
		}
	}
	summary := readFile(t, dir, "summary.md")
	for _, w := range []string{"fault opc:E_FAIL (in faultcode)", "item1 opc:E_UNKNOWNITEMNAME", "RevisedLocaleID de", "list RevisedSamplingRate 750", "RevisedSamplingRate 250",
		"xsi:nil untyped", "other in vendor namespace: 1", "other in OPC namespace: 1", "Elements 5 and 3 not shown", "xsd:double 1.25E+02"} {
		if !strings.Contains(summary, w) {
			t.Errorf("the summary lacks %q", w)
		}
	}
	if len(p.active) != 0 {
		t.Errorf("subscriptions left: %v", p.active)
	}
}

func TestLeakCheckFindsALeak(t *testing.T) {
	e := newProbe(t, &plant{}, nil)
	r, dir := save(t, e, 0)
	for _, s := range []string{testHost, escape(testItem), testPass, strings.ToUpper(testAnalog)} {
		if err := os.WriteFile(filepath.Join(dir, "cases", "X.txt"), []byte("a "+s+" b"), 0o600); err != nil {
			t.Fatal(err)
		}
		if found, _, err := r.leaks(dir); err != nil || len(found) == 0 {
			t.Errorf("%q is not found (%v)", s, err)
		}
	}
}

func TestOnlyReadsUnlessAllowed(t *testing.T) {
	p := &plant{}
	e := newProbe(t, p, nil)
	plan := e.plan()
	if len(plan) < 60 || len(plan) > 80 {
		t.Errorf("%d requests planned", len(plan))
	}
	e.run(context.Background(), plan)
	for _, op := range p.ops {
		if op == "Write" {
			t.Error("a Write was sent")
		}
	}
	if len(p.ops) != e.sent || e.sent > len(plan) {
		t.Errorf("server saw %d requests, probe counted %d, planned %d", len(p.ops), e.sent, len(plan))
	}
}

func TestGuardWrite(t *testing.T) {
	e := newProbe(t, &plant{}, nil)
	k := kase{id: "G01", op: "Write", payload: write("G01", valuesNo)}
	if e.guardWrite(k, k.request(e.real)) == nil {
		t.Error("Write passes without the flag")
	}
	e.cfg.allowed["write-unknown-item"] = true
	if err := e.guardWrite(k, k.request(e.real)); err != nil {
		t.Error(err)
	}
	v := e.real
	v.invented = testItem
	if e.guardWrite(k, k.request(v)) == nil {
		t.Error("Write to a real item passes")
	}
	two := strings.Replace(k.request(e.real), "<ItemList>", `<ItemList><Items ItemName="x"/>`, 1)
	if e.guardWrite(k, two) == nil {
		t.Error("Write of two items passes")
	}
}

// A server that takes any item name must not get a Write.
func TestNoWriteIfTheInventedItemIsAccepted(t *testing.T) {
	p := &plant{}
	p.reply = func(op, body string) (int, string, string, bool) {
		if op == "Read" {
			return 200, "text/xml", soapReply(`<ReadResponse xmlns="` + nsOPC + `"><RItemList><Items><Value xsi:type="xsd:int">0</Value></Items></RItemList></ReadResponse>`), true
		}
		return 0, "", "", false
	}
	e := newProbe(t, p, func(c *config) { c.allowed["write-unknown-item"] = true })
	e.run(context.Background(), e.plan())
	for _, op := range p.ops {
		if op == "Write" {
			t.Fatal("a Write was sent")
		}
	}
	if o := e.results["G01"]; o == nil || o.ran {
		t.Errorf("G01: %+v", o)
	}
}

func TestEverySubscribeIsCancelledBeforeTheNext(t *testing.T) {
	open := ""
	seen := map[string]bool{}
	for _, k := range allCases() {
		if seen[k.id] {
			t.Errorf("%s exists twice", k.id)
		}
		seen[k.id] = true
		switch k.kind {
		case kindSubscribe:
			if open != "" {
				t.Errorf("%s while %s is open", k.id, open)
			}
			open = k.id
		case kindCancel:
			open = ""
		}
	}
	if open != "" {
		t.Errorf("%s is never cancelled", open)
	}
}

func TestInterruptCancelsTheSubscription(t *testing.T) {
	for _, during := range []string{"Subscribe", "SubscriptionPolledRefresh"} {
		t.Run(during, func(t *testing.T) {
			p := &plant{}
			ctx, interrupt := context.WithCancel(context.Background())
			defer interrupt()
			p.hook = func(op string) {
				p.mu.Lock()
				subscribed := p.made > 0
				p.mu.Unlock()
				if op == during && (subscribed || during == "Subscribe") {
					interrupt()
				}
			}
			e := newProbe(t, p, nil)
			plan := e.plan()
			e.run(ctx, plan)
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.made != 1 || len(p.active) != 0 {
				t.Errorf("%d subscriptions made, left: %v", p.made, p.active)
			}
			if last := p.ops[len(p.ops)-1]; last != "SubscriptionCancel" {
				t.Errorf("last request is %s", last)
			}
			if e.stopped == "" || len(e.cleanups) != 1 {
				t.Errorf("stopped %q, %d clean-ups", e.stopped, len(e.cleanups))
			}
			for _, k := range plan {
				if e.results[k.id] == nil {
					t.Errorf("%s is missing from the results", k.id)
				}
			}
		})
	}
}

func TestStops(t *testing.T) {
	page := func(status int, when func(n int, op string) bool) func(*plant) {
		return func(p *plant) {
			n := 0
			p.reply = func(op, _ string) (int, string, string, bool) {
				n++
				if when(n, op) {
					return status, "text/html", "<html>broken</html>", true
				}
				return 0, "", "", false
			}
		}
	}
	for name, c := range map[string]struct {
		set      func(*plant)
		requests int
		reason   string
	}{
		"wrong address":        {page(404, func(int, string) bool { return true }), 1, "is the URL right?"},
		"refused login":        {page(401, func(n int, _ string) bool { return n > 2 }), 3, "HTTP 401"},
		"two 5xx pages":        {page(503, func(n int, _ string) bool { return n > 4 }), 6, "in a row"},
		"cancel does not work": {page(400, func(_ int, op string) bool { return op == "SubscriptionCancel" }), 0, "could not be cancelled"},
	} {
		t.Run(name, func(t *testing.T) {
			p := &plant{}
			c.set(p)
			e := newProbe(t, p, nil)
			e.run(context.Background(), e.plan())
			if !strings.Contains(e.stopped, c.reason) {
				t.Errorf("stopped: %q", e.stopped)
			}
			if c.requests != 0 && len(p.ops) != c.requests {
				t.Errorf("%d requests, want %d", len(p.ops), c.requests)
			}
			if name == "cancel does not work" && p.made != 1 {
				t.Errorf("%d subscriptions made", p.made)
			}
		})
	}
}

// A healthy server that answers each provoking request with an error page
// must not stop the probe.
func TestErrorPagesForProvokingCasesDoNotStop(t *testing.T) {
	p := &plant{}
	p.reply = func(op, body string) (int, string, string, bool) {
		if strings.Contains(body, nsSOAP12) || op == "NoSuchOperation" || op == "none" ||
			strings.Contains(body, "mustUnderstand") || !strings.Contains(body, "</soap:Envelope>") {
			return 500, "text/html", "<html/>", true
		}
		return 0, "", "", false
	}
	for _, items := range []bool{true, false} {
		e := newProbe(t, p, func(c *config) {
			if !items {
				c.items, c.extra = map[string]itemRef{}, nil
			}
		})
		e.run(context.Background(), e.plan())
		if e.stopped != "" {
			t.Errorf("with items %v: %s", items, e.stopped)
		}
	}
}

func TestDryRunConnectsToNobody(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 100)
	go func() {
		for {
			c, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err == nil {
				accepted <- struct{}{}
				_ = c.Close()
			}
		}
	}()
	address := "http://" + l.Addr().String() + "/"
	env := func(k string) string {
		return map[string]string{"REALPROBE_USER": testUser, "REALPROBE_PASSWORD": testPass}[k]
	}
	var out, errOut bytes.Buffer
	args := []string{"-url", address, "-item", testItem, "-out", t.TempDir()}
	if code := run(append(args, "-dry-run", "-write-unknown-item"), env, strings.NewReader(""), &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), escape(testItem)) || strings.Contains(out.String(), testPass) {
		t.Error("the print must show the item and not the password")
	}
	// Without a yes nothing is sent either.
	if code := run(args, env, strings.NewReader("no\n"), &out, &errOut); code != exitError {
		t.Errorf("exit %d", code)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(accepted); n != 0 {
		t.Errorf("%d connections during a dry run", n)
	}
	// The listener does count: a real run is seen.
	run(append(args, "-yes", "-pause", "100ms"), env, strings.NewReader(""), io.Discard, io.Discard)
	if len(accepted) == 0 {
		t.Error("the listener counts nothing")
	}
	_ = l.Close()
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{}, {"-url", "ftp://x"}, {"-url", "http://u:p@x/"}, {"-url", "http://x/", "-pause", "1ms"}, {"-url", "http://x/", "-skip", "Q1"},
		{"-url", "http://x/", "-skip", "A01"}, {"-url", "http://x/", "-item-path", "p"}, {"-url", "http://x/", "-max-requests", "3", "-yes"}, {"-url", "http://x/", "extra"},
	} {
		if code := run(args, func(string) string { return "" }, strings.NewReader(""), io.Discard, io.Discard); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestMaskValue(t *testing.T) {
	for in, want := range map[string]string{
		"-12.50E-03":                "-99.99E-99",
		"2026-01-02T03:04:05+01:00": "9999-99-99T99:99:99+01:00",
		"2026-01-02T03:04:05.12Z":   "9999-99-99T99:99:99.99Z",
		"2026-01-02":                "9999-99-99",
		"03:04:05.5-05:30":          "99:99:99.9-05:30",
		"P1DT2H":                    "P9DT9H",
		"NaN":                       "NaN",
		"true":                      "[true or false]",
		"Ofen 7, läuft":             "xxxx 9, xxxxx",
	} {
		if got := maskValue(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestMaskValuesHidesValues(t *testing.T) {
	e := newProbe(t, &plant{}, nil)
	e.red.maskValues = true
	raw := soapReply(`<ReadResponse xmlns="` + nsOPC + `"><RItemList><Items><Value xsi:type="xsd:string">Rezept 12</Value></Items>` +
		`<Items><Value xsi:type="ArrayOfDouble"><double>47.11</double></Value></Items></RItemList></ReadResponse>`)
	d, err := parseXML(raw)
	if err != nil {
		t.Fatal(err)
	}
	got := e.red.document(raw, d)
	for _, w := range []string{`<Value xsi:type="xsd:string">xxxxxx 99</Value>`, "<double>99.99</double>"} {
		if !strings.Contains(got, w) {
			t.Errorf("no %s in %s", w, got)
		}
	}
}

func TestFaultPlaces(t *testing.T) {
	for want, body := range map[string]string{
		"1.2 [fault soap:Sender (in Code/Value) fault opc:E_FAIL (in Code/Subcode/Value)]": `<e:Envelope xmlns:e="` + nsSOAP12 + `" xmlns:o="` + nsOPC + `"><e:Body><e:Fault><e:Code><e:Value>e:Sender</e:Value><e:Subcode><e:Value>o:E_FAIL</e:Value></e:Subcode></e:Code><e:Reason><e:Text xml:lang="en">x</e:Text></e:Reason></e:Fault></e:Body></e:Envelope>`,
		"1.1 [fault soap:Client (in faultcode)]":                                           `<e:Envelope xmlns:e="` + nsSOAP11 + `"><e:Body><e:Fault><faultcode>e:Client</faultcode><faultstring>E_FAIL: x</faultstring></e:Fault></e:Body></e:Envelope>`,
	} {
		d, err := parseXML(body)
		if err != nil {
			t.Fatal(err)
		}
		r := newRedactor()
		if got := r.document(body, d); got != body {
			t.Errorf("changed without need:\n%s\n%s", body, got)
		}
		if f := extract(d); f.soap+" "+fmt.Sprint(f.codes) != want {
			t.Errorf("%s %v, want %s", f.soap, f.codes, want)
		}
	}
}

func TestParseXMLRefusesWhatIsBroken(t *testing.T) {
	for _, s := range []string{"", "text", "<a>", "<a></b>", "<a/><b/>", "<a b/>", "<a b=c/>", `<a b="c/>`, "<x:a/>", "<a><!-- </a>", "<a"} {
		if _, err := parseXML(s); err == nil {
			t.Errorf("%q is accepted", s)
		}
	}
}

func TestDecodeText(t *testing.T) {
	utf16le := []byte{0xFF, 0xFE, '<', 0, 0xFC, 0, '>', 0}
	utf16be := []byte{0, '<', 0, 0xFC, 0, '>'}
	for _, c := range []struct {
		body []byte
		ct   string
	}{{utf16le, ""}, {utf16be, ""}, {[]byte("<\xfc>"), "text/xml; charset=ISO-8859-1"}, {[]byte("<ü>"), "text/xml; charset=utf-8"}} {
		if got, cs := decodeText(c.body, c.ct); got != "<ü>" {
			t.Errorf("%v: %q (%s)", c.body, got, cs)
		}
	}
}
