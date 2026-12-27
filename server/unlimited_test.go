package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// BenchmarkNoIdentifierLimit_LongTypeName is about time, which
// MaxIdentifierLength < 0 leaves unbounded: every value has a type in one
// namespace, whose name fills the rest of a body of the maximum size.
// Requests with more than Config.MaxItemsPerRequest items are refused while
// they are parsed, but the elements of an array are not limited.
// Config.MaxIdentifierLength states the result;
// xmlda.TestLongNamespace_IsNotReadForEveryValue is what guards it.
func BenchmarkNoIdentifierLimit_LongTypeName(b *testing.B) {
	const elem = `<anyType xsi:type="q:t">1</anyType>`
	for name, items := range map[string]string{
		"900 items, no name": strings.Repeat(`<Items><Value xsi:type="q:-"/></Items>`, 900),
		"900 items":          strings.Repeat(`<Items ItemName="a"><Value xsi:type="q:t">1</Value></Items>`, 900),
		"2000 items":         strings.Repeat(`<Items ItemName="a"><Value xsi:type="q:t">1</Value></Items>`, 2000),
		"20000 items":        strings.Repeat(`<Items ItemName="a"><Value xsi:type="q:t">1</Value></Items>`, 20_000),
		"20000 elements":     `<Items ItemName="a"><Value xsi:type="ArrayOfAnyType">` + strings.Repeat(elem, 20_000) + `</Value></Items>`,
	} {
		body := opElement("Write", `ReturnValuesOnReply="false" xmlns:q="`+strings.Repeat("n", 4<<20-len(items)-2000)+`"`,
			`<ItemList>`+items+`</ItemList>`)
		b.Run(name, func(b *testing.B) {
			h, err := New(Deps{Backend: amplifyingBackend()}, Config{MaxIdentifierLength: -1})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(h.BeginShutdown)
			b.ReportAllocs()
			for b.Loop() {
				h.ServeHTTP(httptest.NewRecorder(), soapPost(strings.NewReader(body)))
			}
		})
	}
}

// TestNoIdentifierLimit_MemoryStaysBounded: without MaxIdentifierLength a
// request can use one long namespace URI in each of its items. The URI
// itself is in memory once, but the error texts that mentioned it each had
// a copy, which made 6 GB of a request of 1 MB.
func TestNoIdentifierLimit_MemoryStaysBounded(t *testing.T) {
	const (
		items       = 300
		uriLen      = 500_000 // so a copy per item is 150 MB
		maxResponse = 2 << 20
		allowed     = 60 << 20
	)
	uri := strings.Repeat("n", uriLen)
	const options = `<Options ReturnItemPath="true" ReturnItemName="true" ReturnDiagnosticInfo="true"/>`
	list := func(op, returnValues, item string) string {
		return opElement(op, `ReturnValuesOnReply="`+returnValues+`" xmlns:q="`+uri+`"`,
			options+`<ItemList>`+strings.Repeat(item, items)+`</ItemList>`)
	}
	write := func(value string) string {
		return list("Write", "false", `<Items ItemName="A">`+value+`</Items>`)
	}
	header := `<SOAP-ENV:Header xmlns:q="` + uri + `">` + strings.Repeat(`<q:h SOAP-ENV:mustUnderstand="1"/>`, items) + `</SOAP-ENV:Header>`

	for name, body := range map[string]string{
		"type that is no name":       write(`<Value xsi:type="q:-"/>`),
		"no name, value returned":    list("Write", "true", `<Items ItemName="A"><Value xsi:type="q:-"/></Items>`),
		"unknown type":               write(`<Value xsi:type="q:t"><q:a/></Value>`),
		"unknown type, returned":     list("Write", "true", `<Items ItemName="A"><Value xsi:type="q:t"><q:a/></Value></Items>`),
		"unknown type, bad value":    write(`<Value xsi:type="q:t"><q:a z:z="1"/></Value>`),
		"element type":               write(`<Value xsi:type="ArrayOfAnyType"><anyType xsi:type="q:-"/></Value>`),
		"QName":                      write(`<Value xsi:type="xsd:QName">q:t</Value>`),
		"QName that is none":         write(`<Value xsi:type="xsd:QName">q:-</Value>`),
		"foreign array element":      write(`<Value xsi:type="ArrayOfInt"><q:x/></Value>`),
		"ValueTypeQualifier":         list("Write", "false", `<Items ItemName="A" ValueTypeQualifier="q:t"><Value xsi:type="xsd:string">x</Value></Items>`),
		"duration of unknown type":   list("Write", "false", `<Items ItemName="A" ValueTypeQualifier="q:t"><Value xsi:type="xsd:duration">x</Value></Items>`),
		"ReqType, Read":              list("Read", "true", `<Items ItemName="A" ReqType="q:t"/>`),
		"ReqType, Subscribe":         list("Subscribe", "true", `<Items ItemName="A" ReqType="q:t"/>`),
		"list's ReqType":             opElement("Read", "", options+`<ItemList ReqType="z:`+uri+`">`+strings.Repeat(`<Items ItemName="A"/>`, items)+`</ItemList>`),
		"list's MaxAge":              opElement("Read", "", options+`<ItemList MaxAge="`+uri+`">`+strings.Repeat(`<Items ItemName="A"/>`, items)+`</ItemList>`),
		"list's Deadband":            opElement("Subscribe", "", options+`<ItemList Deadband="`+uri+`">`+strings.Repeat(`<Items ItemName="A"/>`, items)+`</ItemList>`),
		"list's ItemPath, Read":      opElement("Read", "", options+`<ItemList ItemPath="`+uri+`">`+strings.Repeat(`<Items ItemName="A"/>`, items)+`</ItemList>`),
		"list's ItemPath, Subscribe": opElement("Subscribe", "", options+`<ItemList ItemPath="`+uri+`">`+strings.Repeat(`<Items ItemName="A"/>`, items)+`</ItemList>`),
		"PropertyNames": opElement("GetProperties", `xmlns:q="`+uri+`"`,
			strings.Repeat(`<ItemIDs ItemName="A"/>`, 20)+strings.Repeat(`<PropertyNames>q:t</PropertyNames>`, 20)),
		"PropertyNames, Browse": opElement("Browse", `xmlns:q="`+uri+`"`, strings.Repeat(`<PropertyNames>q:t</PropertyNames>`, items)),
		"headers": strings.Replace(soapEnvelopeOpen, "<SOAP-ENV:Body>", header+"<SOAP-ENV:Body>", 1) +
			`<GetStatus xmlns="` + xmlda.Namespace + `"/>` + soapEnvelopeClose,
		"operations": strings.Replace(soapEnvelopeOpen, "<SOAP-ENV:Body>", `<SOAP-ENV:Body xmlns:q="`+uri+`">`, 1) +
			strings.Repeat(`<q:op/>`, items) + soapEnvelopeClose,
	} {
		t.Run(name, func(t *testing.T) {
			h := newTestHandler(t, amplifyingBackend(), Config{MaxIdentifierLength: -1, MaxResponseBytes: maxResponse}, nil)
			var status, size int
			got := allocatedDuring(func() {
				resp := postSOAP(t, h, body)
				status, size = resp.StatusCode, len(readBody(t, resp))
			})
			t.Logf("status %d, reply of %d bytes, %d MiB allocated", status, size, got>>20)
			if got > allowed {
				t.Errorf("allocated %d MiB for a request of %d KiB", got>>20, len(body)>>10)
			}
			if status != http.StatusOK && status != http.StatusInternalServerError {
				t.Errorf("status %d", status)
			}
		})
	}
}
