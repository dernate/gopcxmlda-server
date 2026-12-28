package memorybackend

import (
	"context"
	"encoding/xml"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/server"
)

type browsed struct {
	Reply struct {
		More     bool   `xml:"MoreElements,attr"`
		Cursor   string `xml:"ContinuationPoint,attr"`
		Elements []struct {
			Name     string `xml:"Name,attr"`
			ItemPath string `xml:"ItemPath,attr"`
			ItemName string `xml:"ItemName,attr"`
			IsItem   bool   `xml:"IsItem,attr"`
		} `xml:"Elements"`
	} `xml:"Body>BrowseResponse"`
}

func post(t *testing.T, h http.Handler, body string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`<e:Envelope xmlns:e="http://schemas.xmlsoap.org/soap/envelope/"><e:Body>`+body+`</e:Body></e:Envelope>`))
	req.Header.Set("Content-Type", "text/xml")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	raw, err := io.ReadAll(rec.Result().Body)
	if err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status %d, %v: %s", rec.Code, err, raw)
	}
	return string(raw)
}

// TestBrowse_ElementsCanBeReadAndPaged, through the server: what Browse names
// can be read by that name (§3.8.2, p.73), and a continuation point comes
// with the reply exactly if there is more than MaxElementsReturned (§3.8.1,
// p.70).
func TestBrowse_ElementsCanBeReadAndPaged(t *testing.T) {
	b := New()
	defer b.Close()
	h, err := server.New(server.Deps{Backend: backend.Backend{Status: b, Reader: b, Browser: b}}, server.Config{})
	if err != nil {
		t.Fatal(err)
	}
	const ns = ` xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/"`
	browse := func(attrs string) browsed {
		t.Helper()
		var r browsed
		if err := xml.Unmarshal([]byte(post(t, h, `<Browse`+ns+` ItemName="Demo" `+attrs+`/>`)), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	direct, err := b.Browse(context.Background(), backend.BrowseRequest{Ref: backend.ItemRef{ItemName: "Demo"}})
	if err != nil {
		t.Fatal(err)
	}
	all := browse("")
	n := len(direct.Elements)
	if len(all.Reply.Elements) != n || n < 2 {
		t.Fatalf("%d elements on the wire, %d from the backend", len(all.Reply.Elements), n)
	}
	for i, el := range all.Reply.Elements {
		want := direct.Elements[i]
		if el.Name != want.Name || el.ItemName != want.Ref.ItemName || el.ItemPath != want.Ref.ItemPath {
			t.Errorf("element %d is %q, %q, %q on the wire, want %q and %+v", i, el.Name, el.ItemPath, el.ItemName, want.Name, *want.Ref)
		}
		reply := post(t, h, `<Read`+ns+`><ItemList><Items ItemPath="`+html.EscapeString(el.ItemPath)+
			`" ItemName="`+html.EscapeString(el.ItemName)+`"/></ItemList></Read>`)
		// Every child of Demo is an item.
		if !el.IsItem || strings.Contains(reply, "ResultID") || !strings.Contains(reply, "<Value") {
			t.Errorf("%q cannot be read by the name that Browse gives:\n%s", el.ItemName, reply)
		}
	}

	for limit, more := range map[int]bool{0: false, 1: true, n - 1: true, n: false, n + 1: false} {
		r := browse(`MaxElementsReturned="` + strconv.Itoa(limit) + `"`)
		if r.Reply.More != more || (r.Reply.Cursor != "") != more {
			t.Errorf("MaxElementsReturned=%d of %d: MoreElements %v, ContinuationPoint %q; want more: %v",
				limit, n, r.Reply.More, r.Reply.Cursor, more)
			continue
		}
		if !more {
			continue
		}
		next := browse(`MaxElementsReturned="` + strconv.Itoa(limit) + `" ContinuationPoint="` + r.Reply.Cursor + `"`)
		if len(next.Reply.Elements) == 0 || next.Reply.Elements[0].Name != direct.Elements[limit].Name {
			t.Errorf("continuing after %d elements gives %+v", limit, next.Reply.Elements)
		}
	}
}
