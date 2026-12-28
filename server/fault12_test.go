package server

import (
	"context"
	"encoding/xml"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// fault12 is what a client that goes by SOAP 1.2 finds in a fault.
type fault12 struct {
	value   string     // local name of Code/Value
	subcode soap.QName // zero if there is none
	text    string
}

// xmlNode is an element with the namespace declarations in scope.
type xmlNode struct {
	name     xml.Name
	attrs    []xml.Attr
	scope    map[string]string
	children []*xmlNode
	text     string
}

func parseNode(d *xml.Decoder, start xml.StartElement, outer map[string]string) (*xmlNode, error) {
	n := &xmlNode{name: start.Name, attrs: start.Attr, scope: map[string]string{}}
	for prefix, uri := range outer {
		n.scope[prefix] = uri
	}
	for _, a := range start.Attr {
		if a.Name.Space == "xmlns" {
			n.scope[a.Name.Local] = a.Value
		}
	}
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			child, err := parseNode(d, tok, n.scope)
			if err != nil {
				return nil, err
			}
			n.children = append(n.children, child)
		case xml.CharData:
			n.text += string(tok)
		case xml.EndElement:
			return n, nil
		}
	}
}

// take returns the children of n if they are exactly the named ones, in this
// order and in the SOAP 1.2 namespace; a name ending in "?" may be missing.
func (n *xmlNode) take(t *testing.T, names ...string) map[string]*xmlNode {
	t.Helper()
	rest, found := n.children, map[string]*xmlNode{}
	for _, name := range names {
		name, optional := strings.CutSuffix(name, "?")
		if len(rest) > 0 && rest[0].name == (xml.Name{Space: soap.NS12, Local: name}) {
			found[name], rest = rest[0], rest[1:]
		} else if !optional {
			t.Fatalf("<%s> has no <%s> where SOAP 1.2 wants it", n.name.Local, name)
		}
	}
	if len(rest) > 0 {
		t.Fatalf("<%s> has a <%s>, which SOAP 1.2 does not allow there", n.name.Local, rest[0].name.Local)
	}
	return found
}

// qname resolves the content of n, which has to have a declared prefix.
func (n *xmlNode) qname(t *testing.T) soap.QName {
	t.Helper()
	prefix, local, ok := strings.Cut(n.text, ":")
	if !ok || local == "" || n.scope[prefix] == "" {
		t.Fatalf("%q is no qualified name with a declared prefix", n.text)
	}
	return soap.QName{Space: n.scope[prefix], Local: local}
}

// parseFault12 reads a response as SOAP 1.2 Part 1, §5.4 defines a fault, and
// fails the test at whatever that does not allow. It shares no code with
// package soap, whose decoder is lenient.
func parseFault12(t *testing.T, raw string) fault12 {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(raw))
	var root *xmlNode
	for root == nil {
		tok, err := d.Token()
		if err != nil {
			t.Fatalf("%v in %s", err, raw)
		}
		if start, ok := tok.(xml.StartElement); ok {
			if root, err = parseNode(d, start, nil); err != nil {
				t.Fatalf("%v in %s", err, raw)
			}
		}
	}
	if root.name != (xml.Name{Space: soap.NS12, Local: "Envelope"}) {
		t.Fatalf("no SOAP 1.2 envelope: %s", raw)
	}
	fault := root.take(t, "Header?", "Body")["Body"].take(t, "Fault")["Fault"].take(t, "Code", "Reason", "Node?", "Role?", "Detail?")

	code := fault["Code"].take(t, "Value", "Subcode?")
	value := code["Value"].qname(t)
	if value.Space != soap.NS12 || !slices.Contains([]string{"VersionMismatch", "MustUnderstand", "DataEncodingUnknown", "Sender", "Receiver"}, value.Local) {
		t.Fatalf("Code/Value is %v, which SOAP 1.2 does not define", value)
	}
	out := fault12{value: value.Local}
	if sub := code["Subcode"]; sub != nil {
		out.subcode = sub.take(t, "Value")["Value"].qname(t)
	}

	text := fault["Reason"].take(t, "Text")["Text"]
	if !slices.ContainsFunc(text.attrs, func(a xml.Attr) bool {
		return a.Name == xml.Name{Space: "http://www.w3.org/XML/1998/namespace", Local: "lang"} && a.Value != ""
	}) {
		t.Fatalf("Reason/Text has no xml:lang: %s", raw)
	}
	out.text = text.text
	return out
}

// codesInSource returns every result code that is written down in the
// library, so that a new one cannot be missing from a test by oversight.
func codesInSource(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	isCode := regexp.MustCompile(`^[ES]_[A-Z_]+$`)
	var codes []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && isCode.MatchString(s) {
					codes = append(codes, s)
				}
			}
			return true
		})
	}
	slices.Sort(codes)
	return slices.Compact(codes)
}

// TestFault12_EveryCode holds, for every code there is, whether a fault with
// it is the sender's or the receiver's; see isSenderFault for the rule. The
// SOAP 1.1 fault with the same code says nothing about that.
func TestFault12_EveryCode(t *testing.T) {
	const sender, receiver = "Sender", "Receiver"
	want := map[string]string{
		// What the request names or asks for is at fault.
		"E_ACCESS_DENIED":            sender,
		"E_BADTYPE":                  sender,
		"E_INVALIDCONTINUATIONPOINT": sender,
		"E_INVALIDFILTER":            sender,
		"E_INVALIDHOLDTIME":          sender,
		"E_INVALIDITEMID":            sender,
		"E_INVALIDITEMNAME":          sender,
		"E_INVALIDITEMPATH":          sender,
		"E_INVALIDPID":               sender,
		"E_NOSUBSCRIPTION":           sender,
		"E_NOTSUPPORTED":             sender,
		"E_RANGE":                    sender,
		"E_READONLY":                 sender,
		"E_UNKNOWNITEMNAME":          sender,
		"E_UNKNOWNITEMPATH":          sender,
		"E_WRITEONLY":                sender,
		// The state of the server is.
		"E_BUSY":        receiver,
		"E_SERVERSTATE": receiver,
		// The code does not tell.
		"E_FAIL":        receiver,
		"E_OUTOFMEMORY": receiver,
		"E_TIMEDOUT":    receiver,
		// These are no faults.
		"S_CLAMP":             receiver,
		"S_DATAQUEUEOVERFLOW": receiver,
		"S_UNSUPPORTEDRATE":   receiver,
	}
	codes := codesInSource(t)
	if len(codes) != len(want) {
		t.Errorf("%d codes in the source, %d in this test", len(codes), len(want))
	}
	check := func(code soap.QName, value string) {
		t.Run(code.Local, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeFault(w, soap.Version12, &soap.Fault{Code: code, Text: "text"})
			if got := parseFault12(t, w.Body.String()); got != (fault12{value, code, "text"}) || w.Code != http.StatusInternalServerError {
				t.Errorf("status %d, %+v; want %s with the subcode %v", w.Code, got, value, code)
			}

			w = httptest.NewRecorder()
			writeFault(w, soap.Version11, &soap.Fault{Code: code, Text: "text"})
			want := faultBytes11(code, "text")
			if got := w.Body.String(); got != want || w.Code != http.StatusInternalServerError {
				t.Errorf("SOAP 1.1: status %d, got\n%s\nwant\n%s", w.Code, got, want)
			}
		})
	}
	for _, code := range codes {
		value, ok := want[code]
		if !ok {
			t.Errorf("%s: is a fault with it the sender's or the receiver's?", code)
			continue
		}
		check(soap.QName{Space: xmlda.Namespace, Local: code}, value)
	}
	// Whatever a vendor means by its code, the name of a standard one included.
	check(soap.QName{Space: "urn:vendor", Local: "E_BROKEN"}, receiver)
	check(soap.QName{Space: "urn:vendor", Local: "E_RANGE"}, receiver)
}

// TestFault12_OnTheWire has the server refuse requests in each way it knows
// and reads the answers as a SOAP 1.2 client does.
func TestFault12_OnTheWire(t *testing.T) {
	opc := func(code xmlda.ErrorCode) soap.QName { return toSoapQName(code) }
	ask := func(t *testing.T, h *Handler, body, value string, subcode soap.QName) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.ReplaceAll(body, soap.NS11, soap.NS12)))
		r.Header.Set("Content-Type", "application/soap+xml")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		got := parseFault12(t, w.Body.String())
		if got.value != value || got.subcode != subcode {
			t.Errorf("%s with the subcode %v, want %s with %v", got.value, got.subcode, value, subcode)
		}
		if got.text == "" {
			t.Error("no text")
		}
	}

	requests := map[string]string{
		"GetStatus":                 getStatusRequestBody("c"),
		"Read":                      readRequestBody([]string{"A"}),
		"Write":                     writeRequestBody("A", "int", "1", false),
		"Browse":                    browseRequestBody(),
		"GetProperties":             getPropertiesRequestBody("A"),
		"Subscribe":                 subscribeRequestBody("A", "h", true),
		"SubscriptionPolledRefresh": polledRefreshRequestBody("x", "", 0, true),
		"SubscriptionCancel":        subscriptionCancelRequestBody("x"),
	}
	for op, body := range requests {
		t.Run("panic/"+op, func(t *testing.T) {
			b := newPanicBackend("GetStatus")
			h := newTestHandler(t, b.backend(b), Config{StatusCacheTTL: -1}, nil)
			ask(t, h, body, "Receiver", opc(xmlda.ErrFail))
		})
		t.Run("unreadable/"+op, func(t *testing.T) {
			h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
			ask(t, h, strings.Replace(body, "</SOAP-ENV:Body>", "", 1), "Sender", soap.QName{})
		})
	}

	old := `<Options RequestDeadline="2001-01-01T00:00:00Z"/>`
	list := `<ItemList><Items ItemName="A"/></ItemList>`
	for name, tc := range map[string]struct {
		body    string
		value   string
		subcode soap.QName
	}{
		"mustUnderstand": {strings.Replace(getStatusRequestBody("c"), "<SOAP-ENV:Body>",
			`<SOAP-ENV:Header><x:h xmlns:x="urn:x" SOAP-ENV:mustUnderstand="1"/></SOAP-ENV:Header><SOAP-ENV:Body>`, 1), "MustUnderstand", soap.QName{}},
		"no operation":        {soapBody(""), "Sender", soap.QName{}},
		"unknown operation":   {opElement("Reed", "", ""), "Sender", opc(xmlda.ErrNotSupported)},
		"no items":            {opElement("Read", "", ""), "Sender", opc(xmlda.ErrFail)},
		"too many items":      {readRequestBody([]string{"A", "B", "C"}), "Sender", opc(xmlda.ErrOutOfMemory)},
		"deadline, Read":      {opElement("Read", "", old+list), "Receiver", opc(xmlda.ErrTimedOut)},
		"deadline, Write":     {opElement("Write", "", old+list), "Receiver", opc(xmlda.ErrTimedOut)},
		"deadline, Subscribe": {opElement("Subscribe", "", old+list), "Receiver", opc(xmlda.ErrTimedOut)},
		"unknown handle":      {polledRefreshRequestBody("x", "", 0, true), "Sender", opc(xmlda.ErrNoSubscription)},
		"hold time":           {polledRefreshRequestBody("x", "2999-01-01T00:00:00Z", 0, true), "Sender", opc(xmlda.ErrInvalidHoldTime)},
		"filter":              {opElement("Browse", `BrowseFilter="none"`, ""), "Sender", opc(xmlda.ErrInvalidFilter)},
		"continuation point":  {opElement("Browse", `ContinuationPoint="x"`, ""), "Sender", opc(xmlda.ErrInvalidContinuationPoint)},
		"too large":           {getStatusRequestBody(strings.Repeat("x", 5000)), "Sender", opc(xmlda.ErrOutOfMemory)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, amplifyingBackend(), Config{MaxItemsPerRequest: 2, MaxRequestBodyBytes: 4000, StrictHoldTime: true}, nil)
			ask(t, h, tc.body, tc.value, tc.subcode)
		})
	}

	t.Run("overload", func(t *testing.T) {
		h := newTestHandler(t, amplifyingBackend(), Config{MaxConcurrentRequests: 2}, nil)
		for range 2 {
			release, ok := h.acquireRequestSlot()
			if !ok {
				t.Fatal("no slot")
			}
			defer release()
		}
		ask(t, h, getStatusRequestBody("c"), "Receiver", opc(xmlda.ErrOutOfMemory))
	})
	for code, value := range map[xmlda.ErrorCode]string{
		xmlda.ErrBusy: "Receiver", xmlda.ErrServerState: "Receiver", xmlda.ErrTimedOut: "Receiver",
		xmlda.ErrAccessDenied: "Sender", xmlda.ErrNotSupported: "Sender",
	} {
		t.Run("backend/"+code.Local, func(t *testing.T) {
			b := &testBrowser{err: &backend.Error{Code: code, Err: errors.New("x")}}
			h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: newTestReader(), Browser: b}, Config{}, nil)
			ask(t, h, browseRequestBody(), value, opc(code))
		})
	}
}

// TestFaultStatus_Is500ByDecision names a decision of the project's owner:
// every fault is answered with 500, a Sender's in SOAP 1.2 as well, for which
// Part 2, §7.5.2.2, Table 20 has 400. It is not an oversight to be corrected;
// the reason is at faultStatus.
func TestFaultStatus_Is500ByDecision(t *testing.T) {
	for _, tc := range []struct {
		code  soap.QName
		value string // of the SOAP 1.2 fault
	}{
		{soap.QName{Space: soap.NS12, Local: "VersionMismatch"}, "VersionMismatch"},
		{soap.QName{Space: soap.NS12, Local: "MustUnderstand"}, "MustUnderstand"},
		{soap.QName{Space: soap.NS12, Local: "DataEncodingUnknown"}, "DataEncodingUnknown"},
		{soap.QName{Space: soap.NS12, Local: "Sender"}, "Sender"},
		{soap.QName{Space: soap.NS12, Local: "Receiver"}, "Receiver"},
		{toSoapQName(xmlda.ErrNoSubscription), "Sender"},
		{toSoapQName(xmlda.ErrBusy), "Receiver"},
	} {
		for _, version := range []soap.Version{soap.Version11, soap.Version12} {
			w := httptest.NewRecorder()
			writeFault(w, version, &soap.Fault{Code: tc.code, Text: "text"})
			if w.Code != 500 {
				t.Errorf("%v in %s: status %d", tc.code, version.NS(), w.Code)
			}
			if version == soap.Version12 {
				if got := parseFault12(t, w.Body.String()); got.value != tc.value {
					t.Errorf("%v: Code/Value %s, want %s", tc.code, got.value, tc.value)
				}
			}
		}
	}
}

// TestFault12_SenderIsTheCallSites: where a fault is written it can be known
// that the message is at fault although the code does not tell.
func TestFault12_SenderIsTheCallSites(t *testing.T) {
	opc := func(code string) soap.QName { return soap.QName{Space: xmlda.Namespace, Local: code} }
	for _, tc := range []struct {
		fault   soap.Fault
		value   string
		subcode soap.QName
	}{
		{soap.Fault{Code: opc("E_FAIL"), Sender: true}, "Sender", opc("E_FAIL")},
		{soap.Fault{Code: opc("E_FAIL")}, "Receiver", opc("E_FAIL")},
		{soap.Fault{Code: opc("E_RANGE")}, "Sender", opc("E_RANGE")},
		{soap.Fault{Sender: true}, "Sender", soap.QName{}},
		{soap.Fault{Code: soap.QName{Space: "urn:v", Local: "E_V"}, Sender: true}, "Sender", soap.QName{Space: "urn:v", Local: "E_V"}},
		// A code of SOAP itself says all there is to say.
		{soap.Fault{Code: soap.QName{Space: soap.NS11, Local: "Server"}, Sender: true}, "Receiver", soap.QName{}},
		{soap.Fault{Code: soap.QName{Space: soap.NS11, Local: "MustUnderstand"}, Sender: true}, "MustUnderstand", soap.QName{}},
		// SOAP 1.1 (§4.4.1) has what stands before a dot be the class.
		{soap.Fault{Code: soap.QName{Space: soap.NS11, Local: "Client.Login"}}, "Sender", soap.QName{Space: soap.NS11, Local: "Client.Login"}},
		{soap.Fault{Code: soap.QName{Space: soap.NS11, Local: "Server.Memory"}}, "Receiver", soap.QName{Space: soap.NS11, Local: "Server.Memory"}},
	} {
		f := tc.fault
		f.Text = "text"
		w := httptest.NewRecorder()
		writeFault(w, soap.Version12, &f)
		if got := parseFault12(t, w.Body.String()); got.value != tc.value || got.subcode != tc.subcode || w.Code != http.StatusInternalServerError {
			t.Errorf("%+v: status %d, %+v; want %s", tc.fault, w.Code, got, tc.value)
		}
	}
}

// TestFault12_ByCause pins the faults whose code does not tell whose they are,
// but whose cause does: the server finds the message itself at fault, which
// "is not to be resent without change" (Part 1, §5.4.6). Next to them stand
// those that look alike and are not the message's fault. In SOAP 1.1 nothing
// of that shows.
func TestFault12_ByCause(t *testing.T) {
	const sender, receiver = "Sender", "Receiver"
	long := strings.Repeat("x", 101)
	list := func(n int) string { return "<ItemList>" + strings.Repeat(`<Items ItemName="A"/>`, n) + "</ItemList>" }
	names := func(n int) string { return strings.Repeat("<PropertyNames>value</PropertyNames>", n) }
	ids := func(n int) string { return strings.Repeat(`<ItemIDs ItemName="A"/>`, n) }
	tooLong := func(field string) string {
		return field + " is longer than the 100 bytes this server is configured to accept"
	}

	cases := map[string]struct {
		cfg     Config
		body    string
		value   string
		code    xmlda.ErrorCode
		text    string
		handler func(*Handler, context.Context, http.ResponseWriter, *wire.Document, opContext) // instead of ServeHTTP
	}{
		"no items, Read":      {body: opElement("Read", "", ""), value: sender, code: xmlda.ErrFail, text: "at least one item is required"},
		"no items, Write":     {body: opElement("Write", "", list(0)), value: sender, code: xmlda.ErrFail, text: "at least one item is required"},
		"no items, Subscribe": {body: opElement("Subscribe", "", list(0)), value: sender, code: xmlda.ErrFail, text: "at least one item is required"},

		"too many, while reading": {body: opElement("Read", "", list(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many <Items> in one Read request (maximum 5)"},
		"too many for one subscription": {cfg: Config{MaxItemsPerSubscription: 2}, body: opElement("Subscribe", "", list(3)), value: sender,
			code: xmlda.ErrOutOfMemory, text: "too many items in one Subscribe request"},
		"too many combinations": {body: opElement("GetProperties", "", ids(3)+names(2)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many item/property combinations in one GetProperties request"},
		// NewDocument finds these first when a request comes in by ServeHTTP.
		"too many, Read": {body: opElement("Read", "", list(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many items in one Read request", handler: (*Handler).handleRead},
		"too many, Write": {body: opElement("Write", "", list(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many items in one Write request", handler: (*Handler).handleWrite},
		"too many, Subscribe": {body: opElement("Subscribe", "", list(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many items in one Subscribe request", handler: (*Handler).handleSubscribe},
		"too many names, Browse": {body: opElement("Browse", "", names(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many property names in one Browse request", handler: (*Handler).handleBrowse},
		"too many names, GetProperties": {body: opElement("GetProperties", "", names(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many property names in one GetProperties request", handler: (*Handler).handleGetProperties},
		"too many, GetProperties": {body: opElement("GetProperties", "", ids(6)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "too many items in one GetProperties request", handler: (*Handler).handleGetProperties},
		"too many handles": {body: opElement("SubscriptionPolledRefresh", "", strings.Repeat("<ServerSubHandles>x</ServerSubHandles>", 6)), value: sender,
			code: xmlda.ErrOutOfMemory, text: "too many subscription handles in one SubscriptionPolledRefresh request", handler: (*Handler).handlePolledRefresh},

		"body too large": {cfg: Config{MaxRequestBodyBytes: 200}, body: opElement("Read", "", list(5)), value: sender, code: xmlda.ErrOutOfMemory,
			text: "the request is larger than the 200 bytes this server is configured to accept"},
		"too long a namespace": {body: opElement("Read", `xmlns:v="`+long+`"`, list(1)), value: sender, code: xmlda.ErrOutOfMemory, text: tooLong("namespace name")},
		"too much memory": {cfg: Config{MaxRequestBodyBytes: 256 << 10, MaxResponseBytes: 2 << 20, MaxBufferedBytes: 3 << 20, MaxItemsPerRequest: -1}, body: opElement("Read", "", "<ItemList>"+strings.Repeat("<Items/>", 25_000)+"</ItemList>"),
			value: sender, code: xmlda.ErrOutOfMemory, text: "the request, with its response, is larger than the 3145728 bytes of memory this server is configured to use"},

		// The same request may be answered once there is less to return, or
		// was in order when it was sent.
		"response too large": {cfg: Config{MaxResponseBytes: 100}, body: opElement("Read", "", list(1)), value: receiver, code: xmlda.ErrOutOfMemory,
			text: "the response would be larger than the 100 bytes this server is configured to send"},
		"deadline passed": {body: opElement("Read", "", `<Options RequestDeadline="2001-01-01T00:00:00Z"/>`+list(1)), value: receiver, code: xmlda.ErrTimedOut,
			text: xmlda.StandardErrorText(xmlda.ErrTimedOut)},
	}
	// What is not of OPC XML-DA is as if it were not there, so it is the
	// message that has no items; see TestForeignElements_AreNotTheProtocols.
	for op, item := range map[string]string{"Read": "", "Subscribe": "", "Write": intValue} {
		tc := cases["no items, Read"]
		tc.body = opElement(op, `xmlns:f="urn:f"`, `<f:ItemList><Items ItemName="A">`+item+`</Items></f:ItemList>`)
		cases["foreign ItemList, "+op] = tc
		tc.body = opElement(op, `xmlns:f="urn:f"`, `<ItemList><f:Items ItemName="A">`+item+`</f:Items></ItemList>`)
		cases["foreign Items, "+op] = tc
	}
	// A request that breaks the schema is unreadable, for which each version
	// of SOAP has a code of its own.
	unreadable := xmlda.ErrorCode{QName: xmlda.QName{Space: soap.NS11, Local: "Client"}}
	for name, request := range map[string]struct{ body, op, reason string }{
		"two lists, Read":        {opElement("Read", "", list(1)+list(1)), "Read", "more than one <ItemList>"},
		"two lists, Write":       {opElement("Write", "", list(1)+list(1)), "Write", "more than one <ItemList>"},
		"two lists, Subscribe":   {opElement("Subscribe", "", list(1)+list(1)), "Subscribe", "more than one <ItemList>"},
		"no name, Browse":        {opElement("Browse", "", "<PropertyNames>a b</PropertyNames>"), "Browse", `PropertyNames "a b" is not a qualified name`},
		"no name, GetProperties": {opElement("GetProperties", "", ids(1)+"<PropertyNames>a b</PropertyNames>"), "GetProperties", `PropertyNames "a b" is not a qualified name`},
	} {
		tc := cases["no items, Read"]
		tc.body, tc.code, tc.text = request.body, unreadable, "invalid "+request.op+" request: "+request.reason
		cases[name] = tc
	}
	for op, request := range map[string]struct{ body, field string }{
		"GetStatus":                 {opElement("GetStatus", `ClientRequestHandle="`+long+`"`, ""), "ClientRequestHandle"},
		"Read":                      {opElement("Read", `ItemPath="`+long+`"`, list(1)), "ItemPath"},
		"Write":                     {opElement("Write", "", `<Options LocaleID="`+long+`"/>`+list(1)), "LocaleID"},
		"Subscribe":                 {opElement("Subscribe", "", `<Options LocaleID="`+long+`"/>`+list(1)), "LocaleID"},
		"SubscriptionPolledRefresh": {opElement("SubscriptionPolledRefresh", "", `<Options LocaleID="`+long+`"/>`), "LocaleID"},
		"SubscriptionCancel":        {opElement("SubscriptionCancel", `ClientRequestHandle="`+long+`"`, ""), "ClientRequestHandle"},
		"Browse":                    {opElement("Browse", `ClientRequestHandle="`+long+`"`, ""), "ClientRequestHandle"},
		"GetProperties":             {opElement("GetProperties", `ItemPath="`+long+`"`, ids(1)), "ItemPath"},
	} {
		tc := cases["too long a namespace"]
		tc.body, tc.text = request.body, tooLong(request.field)
		cases["too long, "+op] = tc
	}

	for name, tc := range cases {
		for _, version := range []soap.Version{soap.Version11, soap.Version12} {
			t.Run(name+"/"+version.NS(), func(t *testing.T) {
				cfg := tc.cfg
				cfg.MaxIdentifierLength = 100
				if cfg.MaxItemsPerRequest == 0 {
					cfg.MaxItemsPerRequest = 5
				}
				h := newTestHandler(t, amplifyingBackend(), cfg, nil)
				body := strings.ReplaceAll(tc.body, soap.NS11, version.NS())
				w := httptest.NewRecorder()
				if tc.handler == nil {
					r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
					r.Header.Set("Content-Type", version.ContentType())
					h.ServeHTTP(w, r)
				} else {
					doc, err := wire.NewDocument([]byte(body))
					if err != nil {
						t.Fatal(err)
					}
					tc.handler(h, context.Background(), w, doc, opContext{})
				}
				if w.Code != http.StatusInternalServerError {
					t.Errorf("status %d, want 500", w.Code)
				}
				if version == soap.Version12 {
					subcode := toSoapQName(tc.code)
					if tc.code == unreadable {
						subcode = soap.QName{} // Sender is all there is to say
					}
					if got := parseFault12(t, w.Body.String()); got != (fault12{tc.value, subcode, tc.text}) {
						t.Errorf("%+v, want %s with %v, %q", got, tc.value, tc.code, tc.text)
					}
				} else if want := faultBytes11(toSoapQName(tc.code), tc.text); w.Body.String() != want {
					t.Errorf("got\n%s\nwant\n%s", w.Body, want)
				}
			})
		}
	}
}

// TestFault12_ResponseBeyondTheMemory: a reply that does not fit is a matter of
// what there is to return, even if the server never has the memory for it.
func TestFault12_ResponseBeyondTheMemory(t *testing.T) {
	h, _, _ := budgetHandler(t)
	body := strings.Replace(readRequestBody([]string{"Big"}), "<ItemList>", strings.Repeat("<x/>", 10_000)+"<ItemList>", 1)
	raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, soap.NS12)))
	if got := parseFault12(t, raw); got.value != "Receiver" || !strings.Contains(got.text, "with its response") {
		t.Errorf("%+v, want Receiver", got)
	}
}

// faultBytes11 is a SOAP 1.1 fault as this library has always sent it.
func faultBytes11(code soap.QName, text string) string {
	text = strings.NewReplacer("<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;").Replace(text)
	return xml.Header + `<SOAP-ENV:Envelope xmlns:SOAP-ENV="` + soap.NS11 + `" xmlns:q0="` + code.Space + `">` +
		`<SOAP-ENV:Header></SOAP-ENV:Header><SOAP-ENV:Body><SOAP-ENV:Fault>` +
		`<faultcode xmlns:q0="` + code.Space + `">q0:` + code.Local + `</faultcode><faultstring>` + text + `</faultstring><detail></detail>` +
		`</SOAP-ENV:Fault></SOAP-ENV:Body></SOAP-ENV:Envelope>`
}

// TestFault12_HeaderBeforeBody: whether the header blocks are understood is
// found out first, and "faults relating to the contents of the SOAP body MUST
// NOT be generated in this step" (Part 1, §2.6). SOAP 1.1 has an order too (§2),
// but its answers are left as they were, to keep them unchanged.
//
// Not covered, because not so: a known operation whose RequestDeadline has
// passed, or which the server's state or a limit forbids, is refused for that.
// §2.6 permits it: "any single fault from the set of possible faults".
func TestFault12_HeaderBeforeBody(t *testing.T) {
	const header = `<SOAP-ENV:Header><x:h xmlns:x="urn:x" SOAP-ENV:mustUnderstand="1"/></SOAP-ENV:Header>`
	for name, tc := range map[string]struct {
		body   string
		code11 string
		metric string
	}{
		"unknown operation": {opElement("Reed", "", ""), "E_NOTSUPPORTED", "unknown:parse"},
		"no operation":      {soapBody(""), "Client", "unknown:parse"},
		"no items":          {opElement("Read", "", ""), "MustUnderstand", "Read:parse"},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(tc.body, "<SOAP-ENV:Body>", header+"<SOAP-ENV:Body>", 1)
			metrics := newCauseMetrics()
			h, err := New(Deps{Backend: amplifyingBackend(), Metrics: metrics}, Config{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(h.BeginShutdown)
			raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, soap.NS12)))
			if !strings.Contains(raw, `<SOAP-ENV:NotUnderstood xmlns:h="urn:x" qname="h:h">`) {
				t.Errorf("the block is not named in a header (§5.4.8): %s", raw)
			}
			got := parseFault12(t, raw)
			if got.value != "MustUnderstand" || got.subcode != (soap.QName{}) || !strings.Contains(got.text, "{urn:x}h") {
				t.Errorf("%+v, want MustUnderstand", got)
			}
			if causes := strings.Join(metrics.causes, " "); causes != tc.metric {
				t.Errorf("counted %s, want %s", causes, tc.metric)
			}
			if f := decodeFault(t, postSOAP(t, h, body)); f == nil || !strings.HasSuffix(f.Code.Local, tc.code11) {
				t.Errorf("SOAP 1.1: %v, want %s", f, tc.code11)
			}
		})
	}
	t.Run("understood", func(t *testing.T) {
		for _, header := range []string{
			`<SOAP-ENV:Header><x:h xmlns:x="urn:x"/></SOAP-ENV:Header>`,
			`<SOAP-ENV:Header><x:h xmlns:x="urn:x" SOAP-ENV:mustUnderstand="1" SOAP-ENV:role="urn:other"/></SOAP-ENV:Header>`,
		} {
			h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
			body := strings.Replace(getStatusRequestBody("c"), "<SOAP-ENV:Body>", header+"<SOAP-ENV:Body>", 1)
			if f := decodeFault(t, postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, soap.NS12))); f != nil {
				t.Errorf("%s: %v", header, f)
			}
		}
	})
}

// TestFault12_ReservedNamespaces: no prefix but xml may be bound to the
// namespace of xml, and none at all to that of xmlns (Namespaces in XML, §3).
// A fault that did so for a header block of the request is no document for a
// parser that knows namespaces; that of Go does not mind, hence the bytes.
func TestFault12_ReservedNamespaces(t *testing.T) {
	const other = `<SOAP-ENV:NotUnderstood xmlns:h="urn:x" qname="h:h"></SOAP-ENV:NotUnderstood>`
	for block, want := range map[string]string{
		`<xml:foo SOAP-ENV:mustUnderstand="1"/>`:   `<SOAP-ENV:NotUnderstood qname="xml:foo"></SOAP-ENV:NotUnderstood>`,
		`<xmlns:foo SOAP-ENV:mustUnderstand="1"/>`: "",
	} {
		h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
		body := strings.Replace(getStatusRequestBody("c"), "<SOAP-ENV:Body>",
			"<SOAP-ENV:Header>"+block+`<x:h xmlns:x="urn:x" SOAP-ENV:mustUnderstand="1"/></SOAP-ENV:Header><SOAP-ENV:Body>`, 1)
		raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, soap.NS12)))
		if got := parseFault12(t, raw); got.value != "MustUnderstand" {
			t.Errorf("%s: %+v, want MustUnderstand", block, got)
		}
		if header := "<SOAP-ENV:Header>" + want + other + "</SOAP-ENV:Header>"; !strings.Contains(raw, header) {
			t.Errorf("%s: want %s in\n%s", block, header, raw)
		}
	}
	// A request that does so itself is no such document either.
	for _, block := range []string{
		`<p:foo xmlns:p="http://www.w3.org/2000/xmlns/" SOAP-ENV:mustUnderstand="1"/>`,
		`<foo xmlns="http://www.w3.org/2000/xmlns/" SOAP-ENV:mustUnderstand="1"/>`,
		`<p:foo xmlns:p="http://www.w3.org/XML/1998/namespace" SOAP-ENV:mustUnderstand="1"/>`,
	} {
		h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
		body := strings.Replace(getStatusRequestBody("c"), "<SOAP-ENV:Body>", "<SOAP-ENV:Header>"+block+"</SOAP-ENV:Header><SOAP-ENV:Body>", 1)
		if got := parseFault12(t, readBody(t, postSOAP(t, h, strings.ReplaceAll(body, soap.NS11, soap.NS12)))); got.value != "Sender" || !strings.Contains(got.text, "malformed request") {
			t.Errorf("%s: %+v, want Sender and that the request is malformed", block, got)
		}
	}
}
