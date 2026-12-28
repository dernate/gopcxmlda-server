package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/backend/backendtest"
	"github.com/dernate/gopcxmlda-server/server"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// serve returns a function that sends the operation element body to a server
// with the backend and returns the reply.
func serve(t *testing.T, be backend.Backend) func(body string) string {
	t.Helper()
	h, err := server.New(server.Deps{Backend: be}, server.Config{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		if err := h.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return func(body string) string {
		t.Helper()
		resp, err := http.Post(srv.URL, "text/xml; charset=utf-8", strings.NewReader(
			`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" `+
				`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><s:Body>`+
				strings.Replace(body, " ", ` xmlns="`+xmlda.Namespace+`" `, 1)+`</s:Body></s:Envelope>`))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		reply, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s", resp.Status, reply)
		}
		return string(reply)
	}
}

func contains(t *testing.T, reply string, patterns ...string) {
	t.Helper()
	for _, p := range patterns {
		if !regexp.MustCompile(p).MatchString(reply) {
			t.Errorf("no %s in %s", p, reply)
		}
	}
}

func TestGettingStarted(t *testing.T) {
	send := serve(t, backend.Backend{Status: &myBackend{start: time.Now()}, Reader: &myBackend{start: time.Now()}})
	contains(t, send(`<GetStatus />`), `ServerState="running"`, `ProductVersion="0.1.0"`)
	contains(t, send(`<Read ><ItemList><Items ItemName="Temperature"/><Items ItemName="Pressure"/></ItemList></Read>`),
		`"xsd:double">21.5<`, `ResultID="[^"]*:E_UNKNOWNITEMNAME"`)
}

func TestBoiler(t *testing.T) {
	b, err := newBoiler()
	if err != nil {
		t.Fatal(err)
	}
	send := serve(t, backend.Backend{Status: b, Reader: b, Writer: b})

	contains(t, send(`<Read ><Options ReturnItemName="true"/><ItemList><Items ItemName="Setpoint"/><Items ItemName="Interval"/><Items ItemName="Curve"/></ItemList></Read>`),
		`"xsd:double">60<`, `ValueTypeQualifier="xsd:duration"[^>]*><Value xsi:type="xsd:string">PT8H<`,
		`ArrayOfDouble"><[^>]*double>20</`, `QualityField="uncertain"`)

	reply := send(`<Subscribe ReturnValuesOnReply="true" SubscriptionPingRate="60000"><ItemList><Items ItemName="Setpoint" ClientItemHandle="c1"/></ItemList></Subscribe>`)
	contains(t, reply, `"xsd:double">60<`, `ClientItemHandle="c1"`)
	handle := regexp.MustCompile(`ServerSubHandle="([^"]+)"`).FindStringSubmatch(reply)
	if handle == nil {
		t.Fatalf("no handle in %s", reply)
	}

	// The int is converted, and 95 is too much. The reply has the type written.
	contains(t, send(`<Write ReturnValuesOnReply="true"><ItemList><Items ItemName="Setpoint"><Value xsi:type="xsd:int">95</Value></Items>`+
		`<Items ItemName="Interval"><Value xsi:type="xsd:string">soon</Value></Items></ItemList></Write>`),
		`"xsd:int">90<`, `S_CLAMP`, `E_BADTYPE`)

	// The server polls the backend, so the change takes a moment.
	refresh := `<SubscriptionPolledRefresh ReturnAllItems="false"><ServerSubHandles>` + handle[1] + `</ServerSubHandles></SubscriptionPolledRefresh>`
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		reply = send(refresh)
		if strings.Contains(reply, ">90<") {
			contains(t, reply, `ClientItemHandle="c1"`, `"xsd:double">90<`)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the change was not reported: %s", reply)
		}
	}
	contains(t, send(`<SubscriptionCancel ServerSubHandle="`+handle[1]+`"/>`), `SubscriptionCancelResponse`)
}

// TestBoiler_Conformance runs the kit for authors of backends.
func TestBoiler_Conformance(t *testing.T) {
	backendtest.Run(t, func(t *testing.T) backendtest.Fixture {
		b, err := newBoiler()
		if err != nil {
			t.Fatal(err)
		}
		return backendtest.Fixture{
			Backend:      backend.Backend{Status: b, Reader: b, Writer: b},
			ReadableItem: backend.ItemRef{ItemName: "Curve"},
			UnknownItem:  backend.ItemRef{ItemName: "Pressure"},
			WritableItem: backend.ItemRef{ItemName: "Setpoint"},
			WriteValue:   xmlda.NewFloat64(70),
		}
	})
}
