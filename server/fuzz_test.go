package server

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// replyWellFormed is what every conforming XML parser asks of a document
// with namespaces, and encoding/xml does not check by itself.
func replyWellFormed(doc []byte) error {
	d := xml.NewDecoder(bytes.NewReader(doc))
	scopes := []map[string]string{{"xml": "http://www.w3.org/XML/1998/namespace"}}
	roots := 0
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if len(scopes) != 1 || roots != 1 {
				return fmt.Errorf("%d elements open, %d roots", len(scopes)-1, roots)
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch tok := tok.(type) {
		case xml.EndElement:
			if len(scopes) == 1 {
				return errors.New("end tag without a start tag")
			}
			scopes = scopes[:len(scopes)-1]
		case xml.StartElement:
			if len(scopes) == 1 {
				roots++
			}
			scope := map[string]string{}
			for p, uri := range scopes[len(scopes)-1] {
				scope[p] = uri
			}
			seen := map[xml.Name]bool{}
			for _, a := range tok.Attr {
				if seen[a.Name] {
					return fmt.Errorf("<%s>: duplicate attribute %v", tok.Name.Local, a.Name)
				}
				seen[a.Name] = true
				if a.Name.Space == "xmlns" {
					if a.Value == "" {
						return fmt.Errorf("prefix %q bound to nothing", a.Name.Local)
					}
					scope[a.Name.Local] = a.Value
				}
			}
			expanded := map[xml.Name]bool{}
			for i, n := range append([]xml.Name{tok.Name}, attrNames(tok.Attr)...) {
				if strings.Contains(n.Local, ":") {
					return fmt.Errorf("%q is no qualified name", n.Local)
				}
				if n.Space == "" || n.Space == "xmlns" {
					continue
				}
				uri, ok := scope[n.Space]
				if !ok {
					return fmt.Errorf("unbound prefix %q", n.Space)
				}
				if e := (xml.Name{Space: uri, Local: n.Local}); i > 0 {
					if expanded[e] {
						return fmt.Errorf("duplicate attribute %v", e)
					}
					expanded[e] = true
				}
			}
			scopes = append(scopes, scope)
		}
	}
}

func attrNames(attrs []xml.Attr) []xml.Name {
	out := make([]xml.Name, len(attrs))
	for i, a := range attrs {
		out[i] = a.Name
	}
	return out
}

// FuzzServeHTTP sends arbitrary requests to a server that has every
// operation. It must not panic, and whatever it answers is a well-formed
// document with a status that says what happened. The seeds' replies are also
// checked against the schema by internal/schemacheck.
func FuzzServeHTTP(f *testing.F) {
	const soap11, soap12 = "text/xml; charset=utf-8", "application/soap+xml; charset=utf-8"
	for _, dir := range []string{"requests", "responses"} {
		files, err := filepath.Glob(filepath.Join("../testdata", dir, "*.xml"))
		if err != nil || len(files) == 0 {
			f.Fatal("no testdata documents", err)
		}
		for _, name := range files {
			raw, err := os.ReadFile(name)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(raw, soap11)
		}
	}
	const value = `<Value xsi:type="xsd:int">5</Value>`
	for _, s := range []string{
		opElement("GetStatus", `LocaleID="de" ClientRequestHandle="c"`, ""),
		opElement("Read", "", `<Options ReturnDiagnosticInfo="true" ReturnItemName="true" ReturnErrorText="true"/><ItemList ReqType="xsd:string"><Items ItemName="int"/><Items ItemName="array"/><Items ItemName="nothing" ClientItemHandle="h"/></ItemList>`),
		opElement("Write", `ReturnValuesOnReply="true"`, `<ItemList><Items ItemName="int">`+value+`</Items><Items ItemName="array"><Value xsi:type="ArrayOfAnyType"><anyType xsi:type="xsd:string">x</anyType><anyType xsi:nil="true"/></Value></Items></ItemList>`),
		opElement("Write", "", `<ItemList><Items ItemName="int"><Value xmlns:v="urn:v" xsi:type="v:T"><v:a k="1">x</v:a></Value><Quality QualityField="bad"/></Items></ItemList>`),
		opElement("Subscribe", `ReturnValuesOnReply="true"`, `<ItemList EnableBuffering="true" Deadband="1"><Items ItemName="int" ClientItemHandle="h"/><Items ItemName="nothing"/></ItemList>`),
		opElement("SubscriptionPolledRefresh", `ReturnAllItems="true"`, `<ServerSubHandles>nothing</ServerSubHandles>`),
		opElement("SubscriptionCancel", `ServerSubHandle="nothing"`, ""),
		opElement("Browse", `ReturnAllProperties="true" ReturnPropertyValues="true" MaxElementsReturned="1"`, ""),
		opElement("GetProperties", `ReturnAllProperties="true" ReturnPropertyValues="true"`, `<ItemIDs ItemName="int"/>`),
		opElement("NoSuchOperation", "", ""),
		`<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope"><e:Header><h xmlns="urn:h" e:mustUnderstand="true"/></e:Header><e:Body/></e:Envelope>`,
	} {
		f.Add([]byte(s), soap11)
		f.Add([]byte(s), soap12)
	}
	f.Add([]byte("<a/>"), "text/xml; charset=iso-8859-1")
	for _, contentType := range []string{
		"application/soap+xml; charset=ISO-8859-1; action=urn:a", `text/xml; a="x;\\"; charset = "utf-8"; b`,
		"text/xml; charset=utf-8; charset=iso-8859-1", `text/xml; charset="utf-8`,
	} {
		f.Add([]byte("<a>\xc3\xbc</a>"), contentType)
	}
	f.Fuzz(func(t *testing.T, body []byte, contentType string) {
		reader := newTestReader()
		reader.Set(backend.ItemRef{ItemName: "int"}, xmlda.NewInt32(1))
		reader.Set(backend.ItemRef{ItemName: "array"}, xmlda.NewArrayValue(xmlda.NewStringArray([]string{"a", "<&>"})))
		be := amplifyingBackend()
		be.Reader, be.Writer = reader, &testWriter{reader: reader}
		log := &recordingLogger{}
		h, err := New(Deps{Backend: be, Clock: clock.Real{}, Logger: log},
			Config{MaxPolledRefreshWait: time.Millisecond, ReapInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Shutdown(t.Context()) }()
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		for _, line := range log.Lines() {
			if strings.Contains(line, "panic") || strings.Contains(line, "be encoded") || strings.Contains(line, "be represented") {
				t.Fatalf("logged: %s", line)
			}
		}
		switch rec.Code {
		case http.StatusOK, http.StatusBadRequest, http.StatusUnsupportedMediaType,
			http.StatusRequestEntityTooLarge, http.StatusInternalServerError:
		default:
			t.Fatalf("status %d", rec.Code)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("status %d without a body", rec.Code)
		}
		if strings.Contains(rec.Header().Get("Content-Type"), "xml") {
			if err := replyWellFormed(rec.Body.Bytes()); err != nil {
				t.Fatalf("the reply is not well-formed: %v\n%s", err, rec.Body.Bytes())
			}
		} else if rec.Code == http.StatusOK {
			t.Fatalf("a reply of type %q", rec.Header().Get("Content-Type"))
		}
	})
}
