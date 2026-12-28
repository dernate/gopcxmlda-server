package plantbackend

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/server"
)

// TestWrite_QualityNotGood_KeepsTheValue: with a quality other than good, the
// value of a write is ignored (§3.4.1, p.52). A client that asks for the
// values sees the one the item kept, and the quality it wrote.
func TestWrite_QualityNotGood_KeepsTheValue(t *testing.T) {
	b := New()
	defer b.Close()
	h, err := server.New(server.Deps{Backend: backend.Backend{Status: b, Reader: b, Writer: b}}, server.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// Above the range, which is not to matter for a value that is ignored.
	write := `<e:Envelope xmlns:e="http://schemas.xmlsoap.org/soap/envelope/"><e:Body>` +
		`<Write xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/" ReturnValuesOnReply="true" ` +
		`xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<ItemList><Items ItemName="Plant/BuildingA/Line1/Motor1/Speed"><Value xsi:type="xsd:double">5000</Value>` +
		`<Quality QualityField="uncertain"/></Items></ItemList></Write></e:Body></e:Envelope>`
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(write))
	req.Header.Set("Content-Type", "text/xml")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatal(err)
	}
	reply := string(body)
	if !strings.Contains(reply, `>0</Value>`) || !strings.Contains(reply, `QualityField="uncertain"`) {
		t.Errorf("want the value 0, kept, and the quality uncertain:\n%s", reply)
	}
	if strings.Contains(reply, "ResultID") || strings.Contains(reply, "5000") {
		t.Errorf("the ignored value was looked at:\n%s", reply)
	}
}
