package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
)

const maxBody = 2 << 20 // of an answer, in bytes

type config struct {
	url                *url.URL
	user, password     string // Basic auth
	headerName, header string // one more header
	tls                *tls.Config

	pause, timeout time.Duration
	maxRequests    int
	allowed        map[string]bool // the flags a kase can ask for
	skip           map[string]bool

	items map[string]itemRef
	extra []itemRef

	log func(format string, a ...any)
}

type outcome struct {
	kase
	ran    bool
	reason string // why it did not run

	seq         int
	start       time.Time
	took        time.Duration
	contentType string
	action      string
	request     string // with placeholders
	status      int
	proto       string
	header      http.Header
	length      int64
	chunked     bool
	raw         string // decoded to UTF-8; never saved
	charset     string
	truncated   bool
	doc         *document
	parseErr    error
	failure     string // the class of a transport error
}

type engine struct {
	cfg    config
	client *http.Client
	red    *redactor
	real   vars
	safe   vars // the same with placeholders

	results  map[string]*outcome
	cleanups []*outcome
	sent     int
	trouble  int
	stopped  string // why the probe ended early

	active       string // ServerSubHandle that is not yet cancelled
	activeFrom   string
	subLost      string // the Subscribe whose answer never came
	clockOffset  time.Duration
	inventedSafe bool // D01 has shown that the invented item does not exist
}

func randomHex() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err) // No randomness: the invented names would not be safe.
	}
	return hex.EncodeToString(b)
}

func newEngine(cfg config) *engine {
	e := &engine{cfg: cfg, red: newRedactor(), results: map[string]*outcome{}}
	e.client = &http.Client{
		Transport: &http.Transport{
			// No proxy: the request must not go anywhere but to the server.
			Proxy:           nil,
			TLSClientConfig: cfg.tls,
			// A connection per request. On a reused one Go may silently send
			// a request again if the server has just closed it.
			DisableKeepAlives:  true,
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	e.real = vars{items: cfg.items, extra: cfg.extra,
		invented: "realprobe-no-such-item-" + randomHex(), bogusHandle: "realprobe-no-such-handle-" + randomHex()}
	e.safe = vars{items: map[string]itemRef{}, invented: "INVENTED-ITEM", bogusHandle: "INVENTED-HANDLE"}

	e.red.addURL(cfg.url)
	e.red.addSecret(cfg.user, "USER", false)
	e.red.addSecret(cfg.password, "PASSWORD", false)
	e.red.addSecret(cfg.header, "HEADERVALUE", false)
	if cfg.user != "" {
		r := &http.Request{Header: http.Header{}}
		r.SetBasicAuth(cfg.user, cfg.password)
		e.red.addSecret(strings.TrimPrefix(r.Header.Get("Authorization"), "Basic "), "CREDENTIALS", false)
	}
	if h, err := os.Hostname(); err == nil {
		e.red.addSecret(h, "PROBEHOST", true)
	}
	e.red.known[strings.ToLower(e.real.invented)] = e.safe.invented
	e.red.known[strings.ToLower(e.real.bogusHandle)] = e.safe.bogusHandle
	e.red.addSecret(e.real.invented, e.safe.invented, true)
	e.red.addSecret(e.real.bogusHandle, e.safe.bogusHandle, true)
	n := 0
	placeholder := func(r itemRef) itemRef {
		n++
		return itemRef{e.red.addName(r.Name, fmt.Sprintf("ITEM%d", n)), e.red.addName(r.Path, fmt.Sprintf("PATH%d", n))}
	}
	for _, role := range []string{roleItem, roleAnalog, roleWriteOnly, roleString} {
		if r, ok := cfg.items[role]; ok {
			e.safe.items[role] = placeholder(r)
		}
	}
	for _, r := range cfg.extra {
		e.safe.extra = append(e.safe.extra, placeholder(r))
	}
	return e
}

// missing says why k cannot run with this configuration, "" if it can.
func (e *engine) missing(k kase) string {
	if e.cfg.skip[k.id] {
		return "left out with -skip"
	}
	if k.flag != "" && !e.cfg.allowed[k.flag] {
		return "needs -" + k.flag
	}
	switch k.needs {
	case "":
	case roleAny:
		_, a := e.cfg.items[roleItem]
		_, b := e.cfg.items[roleAnalog]
		_, c := e.cfg.items[roleString]
		if !a && !b && !c && len(e.cfg.extra) == 0 {
			return "needs -item, -analog-item, -string-item or -extra-item"
		}
	default:
		if _, ok := e.cfg.items[k.needs]; !ok {
			return "needs -" + k.needs
		}
	}
	return ""
}

// plan returns the cases that will run, in their order, and notes the
// others as not run. A case that depends on a Subscribe goes with it.
func (e *engine) plan() []kase {
	var plain, lone, subs, last []kase
	lastSub := ""
	for _, k := range allCases() {
		why := e.missing(k)
		switch k.kind {
		case kindSubscribe:
			lastSub = why
		case kindUsesSub, kindCancel:
			if lastSub != "" {
				why = lastSub
			} else if k.kind == kindCancel {
				why = "" // A subscription that is made is also cancelled.
			}
		}
		if why != "" {
			e.results[k.id] = &outcome{kase: k, reason: why}
			continue
		}
		switch {
		case k.flag == "write-unknown-item":
			last = append(last, k)
		case k.kind != kindPlain:
			subs = append(subs, k)
		case k.lone:
			lone = append(lone, k)
		default:
			plain = append(plain, k)
		}
	}
	var out []kase
	for i, k := range plain {
		out = append(out, k)
		if i > 0 && len(lone) > 0 {
			out = append(out, lone[0])
			lone = lone[1:]
		}
	}
	return append(append(append(out, lone...), subs...), last...)
}

// run sends the planned cases, one at a time.
func (e *engine) run(ctx context.Context, plan []kase) {
	defer e.cancelActive("the end of the run")
	for i, k := range plan {
		if e.stopped == "" && ctx.Err() != nil {
			e.stopped = "interrupted by the operator"
		}
		if e.stopped != "" {
			e.results[k.id] = &outcome{kase: k, reason: "probe had stopped: " + e.stopped}
			continue
		}
		if why := e.notNow(k); why != "" {
			e.results[k.id] = &outcome{kase: k, reason: why}
			e.cfg.log("[%2d/%d] %s not run: %s", i+1, len(plan), k.id, why)
			continue
		}
		if e.sent > 0 {
			select {
			case <-ctx.Done():
				e.stopped = "interrupted by the operator"
				e.results[k.id] = &outcome{kase: k, reason: "probe had stopped: " + e.stopped}
				continue
			case <-time.After(e.cfg.pause):
			}
		}
		o := e.exchange(ctx, k)
		e.results[k.id] = o
		e.cfg.log("[%2d/%d] %s %s", i+1, len(plan), k.id, o.brief())
		e.after(ctx, k, o)
	}
}

func (e *engine) notNow(k kase) string {
	switch {
	case k.needsCP && e.real.continuation == "":
		return "F01 returned no ContinuationPoint"
	case (k.kind == kindUsesSub || k.kind == kindCancel) && e.active == "":
		return "there is no subscription, see the Subscribe before it"
	case k.kind == kindSubscribe && e.subLost != "":
		return "the answer to " + e.subLost + " was lost, so a subscription may still exist; no second one is made"
	case k.op == "Write" && !e.inventedSafe:
		return "D01 did not show that the server refuses the invented item name"
	}
	return ""
}

// after draws the conclusions from an answer.
func (e *engine) after(ctx context.Context, k kase, o *outcome) {
	soap := o.doc.isSOAP()
	body := o.doc.body()

	switch {
	case o.failure == "interrupted":
		e.stopped = "interrupted by the operator"
	case o.status == http.StatusUnauthorized || o.status == http.StatusProxyAuthRequired || o.status == http.StatusForbidden && !soap:
		// Going on could lock the account.
		e.stopped = fmt.Sprintf("HTTP %d: the server does not let the probe in", o.status)
	case o.failure != "" || o.status >= 500 && !soap:
		if e.trouble++; e.trouble >= 2 {
			e.stopped = "two connection errors or 5xx answers without a SOAP body in a row, the second at " + k.id
		}
	default:
		e.trouble = 0
	}
	if k.id == "A01" && e.stopped == "" && !soap {
		e.stopped = "the first GetStatus got no SOAP answer; is the URL right?"
	}

	switch k.kind {
	case kindSubscribe:
		handle := ""
		if body != nil {
			handle, _ = body.attr("ServerSubHandle")
		} else if m := reHandle.FindStringSubmatch(o.raw); m != nil {
			handle = unescape(m[1]) // of an answer that is no proper XML
		}
		if handle != "" {
			e.active, e.activeFrom = handle, k.id
			e.setHandle(handle)
		} else if o.failure != "" || o.truncated {
			e.subLost = k.id
		}
	case kindCancel:
		if soap && body != nil && body.local != "Fault" {
			e.active = ""
		} else if !e.cancelActive(k.id + " failed") {
			if e.stopped == "" {
				e.stopped = "the subscription of " + e.activeFrom + " could not be cancelled"
			}
		}
	}

	switch k.id {
	case "D01":
		if body != nil {
			items := body.child("RItemList").children("Items")
			if len(items) == 1 {
				id, _ := items[0].attr("ResultID")
				_, local := splitName(id)
				e.inventedSafe = strings.HasPrefix(local, "E_")
			} else {
				e.inventedSafe = body.local == "Fault"
			}
		}
	case "F01":
		if cp, ok := body.attr("ContinuationPoint"); ok && len(cp) < 8192 {
			e.real.continuation = cp
			e.safe.continuation = e.red.name("CONTINUATION", cp)
		}
	}
	if k.op == "GetStatus" && body != nil {
		e.red.learnVendor(o.doc)
		if t, ok := body.child("GetStatusResult").attr("ReplyTime"); ok && !e.real.serverNowSure {
			if at, err := time.Parse(time.RFC3339Nano, t); err == nil {
				e.clock(at)
			}
		}
	}
	if ctx.Err() != nil && e.stopped == "" {
		e.stopped = "interrupted by the operator"
	}
}

var reHandle = regexp.MustCompile(`ServerSubHandle\s*=\s*["']([^"'<>]+)["']`)

func (e *engine) setHandle(h string) {
	e.real.handle = h
	e.safe.handle = e.red.name("HANDLE", h)
}

// clock notes how far the server's clock is from ours.
func (e *engine) clock(server time.Time) {
	e.clockOffset = time.Until(server)
	e.real.serverNowSure = true
}

// cancelActive cancels the subscription that is still open, with one
// request and no repetition. It does not look at the interruption by the
// operator: this is the request that must go out then.
func (e *engine) cancelActive(why string) bool {
	if e.active == "" {
		return true
	}
	handle := e.active
	e.active = ""
	e.setHandle(handle)
	id := fmt.Sprintf("Z%02d", len(e.cleanups)+1)
	k := kase{id: id, question: "Clean-up: cancel of the subscription from " + e.activeFrom + " (" + why + ")",
		op: "SubscriptionCancel", kind: kindCancel, payload: cancel(id)}
	o := e.exchange(context.Background(), k)
	e.cleanups = append(e.cleanups, o)
	ok := o.doc.isSOAP() && o.doc.body() != nil && o.doc.body().local != "Fault"
	if ok {
		e.cfg.log("clean-up: subscription of %s cancelled (%s)", e.activeFrom, why)
	} else {
		e.cfg.log("clean-up: subscription of %s NOT confirmed as cancelled: %s. The server drops it by itself after its SubscriptionPingRate.", e.activeFrom, o.brief())
	}
	return ok
}

// guardWrite refuses every Write that is not the one the probe is allowed
// to send. It reads the finished request, so a mistake in a case cannot
// get past it.
func (e *engine) guardWrite(k kase, request string) error {
	if !strings.Contains(request, "Write") {
		return nil
	}
	d, err := parseXML(request)
	if err != nil {
		return fmt.Errorf("a request that names Write must be readable: %w", err)
	}
	b := d.body()
	if b == nil || b.local != "Write" {
		return nil
	}
	if !e.cfg.allowed["write-unknown-item"] {
		return errors.New("no Write without -write-unknown-item")
	}
	items := b.child("ItemList").children("Items")
	if len(items) != 1 {
		return errors.New("a Write of more or less than one item")
	}
	if name, _ := items[0].attr("ItemName"); name != e.real.invented || !strings.HasPrefix(name, "realprobe-no-such-item-") {
		return errors.New("a Write to something else than the invented item")
	}
	return nil
}

func (e *engine) exchange(ctx context.Context, k kase) *outcome {
	if e.real.serverNowSure {
		e.real.serverNow = time.Now().Add(e.clockOffset)
	} else {
		e.real.serverNow = time.Now()
	}
	e.safe.serverNow, e.safe.serverNowSure = e.real.serverNow, e.real.serverNowSure

	o := &outcome{kase: k, ran: true, start: time.Now(), length: -1}
	o.contentType, o.action = k.headers()
	body := k.request(e.real)
	o.request = k.request(e.safe)

	limit := e.cfg.maxRequests
	if strings.HasPrefix(k.id, "Z") {
		limit++ // The clean-up must always be possible.
	}
	if e.sent >= limit {
		o.ran, o.reason = false, "the limit of requests is reached"
		e.stopped = o.reason
		return o
	}
	if err := e.guardWrite(k, body); err != nil {
		o.ran, o.reason = false, "refused by the probe itself: "+err.Error()
		return o
	}

	// A Subscribe that has gone out is waited for even if the operator
	// interrupts: without its answer it could not be cancelled.
	base := ctx
	if k.kind == kindSubscribe {
		base = context.Background()
	}
	rctx, stop := context.WithTimeout(base, e.cfg.timeout)
	defer stop()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, e.cfg.url.String(), bytes.NewReader([]byte(body)))
	if err != nil {
		o.failure = "request could not be built"
		return o
	}
	e.setHeaders(req, o)
	e.sent++
	o.seq = e.sent
	resp, err := e.client.Do(req)
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		o.status, o.proto, o.header = resp.StatusCode, resp.Proto, resp.Header
		o.length = resp.ContentLength
		o.chunked = len(resp.TransferEncoding) > 0
		var b []byte
		b, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if len(b) > maxBody {
			b, o.truncated = b[:maxBody], true
		}
		o.raw, o.charset = decodeText(b, resp.Header.Get("Content-Type"))
		if len(b) > 0 {
			o.doc, o.parseErr = parseXML(o.raw)
		}
	}
	o.took = time.Since(o.start)
	if err != nil {
		if ctx.Err() != nil && base == ctx {
			o.failure = "interrupted"
		} else {
			o.failure = classify(err)
			// The full error names the address; it is shown, not saved.
			e.cfg.log("     %s: %v (this line is not saved)", k.id, err)
		}
	}
	return o
}

func (e *engine) setHeaders(req *http.Request, o *outcome) {
	req.Header.Set("User-Agent", "opc-xmlda-realprobe")
	req.Header.Set("Content-Type", o.contentType)
	if o.action != "" {
		// Not with Set, which would write "Soapaction".
		req.Header["SOAPAction"] = []string{o.action}
	}
	if e.cfg.headerName != "" {
		req.Header.Set(e.cfg.headerName, e.cfg.header)
	}
	if e.cfg.user != "" {
		req.SetBasicAuth(e.cfg.user, e.cfg.password)
	}
}

// classify names a transport error without its details.
func classify(err error) string {
	var dns *net.DNSError
	var ne net.Error
	var ca *tls.CertificateVerificationError
	switch {
	case errors.As(err, &ca):
		return "TLS certificate not accepted"
	case errors.As(err, &dns):
		return "host name not found"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed by the server"
	case strings.Contains(err.Error(), "tls:"):
		return "TLS error"
	}
	return "other connection error"
}

// decodeText brings a body to UTF-8 and says what it was.
func decodeText(b []byte, contentType string) (text, charset string) {
	_, params, _ := mime.ParseMediaType(contentType)
	charset = strings.ToLower(params["charset"])
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:]), "utf-8 with BOM"
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{'<', 0}):
		return utf16Text(b, 0), "utf-16le"
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}), bytes.HasPrefix(b, []byte{0, '<'}):
		return utf16Text(b, 1), "utf-16be"
	}
	if m := reXMLEncoding.FindSubmatch(b); m != nil && charset == "" {
		charset = strings.ToLower(string(m[1]))
	}
	switch charset {
	case "iso-8859-1", "latin1", "windows-1252", "iso-8859-15":
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r), charset
	}
	return strings.ToValidUTF8(string(b), "\ufffd"), charset
}

var reXMLEncoding = regexp.MustCompile(`^<\?xml[^>]*encoding=["']([A-Za-z0-9._\-]+)["']`)

// utf16Text decodes UTF-16; low is the place of a pair's low byte.
func utf16Text(b []byte, low int) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		hi, lo := b[i+1-low], b[i+low]
		u = append(u, uint16(hi)<<8|uint16(lo))
	}
	return strings.TrimPrefix(string(utf16.Decode(u)), "\ufeff")
}

func (o *outcome) brief() string {
	if !o.ran {
		return "not run: " + o.reason
	}
	if o.failure != "" {
		return o.failure
	}
	f := extract(o.doc)
	return fmt.Sprintf("HTTP %d, SOAP %s, %d ms", o.status, f.soap, o.took.Milliseconds())
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
