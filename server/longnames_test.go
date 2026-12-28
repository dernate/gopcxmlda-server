package server

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/soap"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestLongNames_AreQuotedShortened: a client chooses the names of elements,
// attributes and types too, not only what is in them, and an error that quotes
// one goes into the reply and the log.
func TestLongNames_AreQuotedShortened(t *testing.T) {
	long := strings.Repeat("n", 12_000)
	const head = `<e:Envelope xmlns:e="` + soap.NS11 + `" xmlns="` + xmlda.Namespace + `" xmlns:xsd="` + xmlda.XSDNamespace + `" xmlns:xsi="` + wire.XSINamespace + `" xmlns:v="urn:v">`
	body := func(content string) string { return head + `<e:Body>` + content + `</e:Body></e:Envelope>` }
	write := func(item string) string {
		return body(`<Write ReturnValuesOnReply="true"><Options ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="A" ` + item + `</Items></ItemList></Write>`)
	}
	value := func(typ, content string) string {
		return write(`><Value xsi:type="` + typ + `">` + content + `</Value>`)
	}
	for name, doc := range map[string]string{
		"element in a scalar":        value("xsd:int", `<LONG/>`),
		"element in an array":        value("ArrayOfInt", `<LONG/>`),
		"element in an array of any": value("ArrayOfAnyType", `<v:LONG/>`),
		"element without a type":     value("ArrayOfAnyType", `<LONG/>`),
		"element type":               value("ArrayOfInt", `<int xsi:type="v:LONG">1</int>`),
		"array type":                 value("ArrayOfLONG", `<int>1</int>`),
		"type of the protocol":       value("LONG", `1`),
		"type of XML Schema":         value("xsd:LONG", `1`),
		"type of a vendor":           value("v:LONG", `<a:b/>`),
		"type in an array":           value("ArrayOfAnyType", `<anyType xsi:type="xsd:LONG">1</anyType>`),
		"prefix":                     value("LONG:a", `1`),
		"prefix in a vendor's value": value("v:T", `<LONG:b/>`),
		"no name in a vendor's":      value("v:T", `<v:1LONG/>`),
		"empty prefix in a vendor's": value("v:T", `<a xmlns:LONG=""/>`),
		"QName":                      value("xsd:QName", `LONG:a`),
		"result code":                write(`ResultID="LONG:a"><Value xsi:type="xsd:int">1</Value>`),
		"qualifier":                  write(`ValueTypeQualifier="LONG:a"><Value xsi:type="xsd:int">1</Value>`),
		"requested type":             body(`<Read><Options ReturnDiagnosticInfo="true"/><ItemList><Items ItemName="A" ReqType="v:LONG"/><Items ItemName="A" ReqType="LONG:a"/></ItemList></Read>`),
		"property":                   body(`<GetProperties><ItemIDs ItemName="A"/><PropertyNames>LONG:a</PropertyNames></GetProperties>`),
		"operation":                  body(`<LONG/>`),
		"operation of a vendor":      body(`<v:LONG/>`),
		"second operation":           body(`<GetStatus/><LONG/>`),
		"end tag":                    `<LONG></a>`,
		"end tag of another":         `<a></LONG>`,
		"root":                       `<LONG/>`,
		"second root":                body(`<GetStatus/>`) + `<LONG/>`,
		"attribute twice":            body(`<GetStatus LONG="" LONG=""/>`),
		"attribute twice in element": body(`<LONG a="" a=""/>`),
		"attribute without value":    body(`<GetStatus LONG/>`),
		"header block":               head + `<e:Header><v:LONG e:mustUnderstand="1"/></e:Header><e:Body><GetStatus/></e:Body></e:Envelope>`,
		"reserved prefix":            body(`<GetStatus xmlns:LONG="http://www.w3.org/XML/1998/namespace"/>`),
	} {
		h := newTestHandler(t, amplifyingBackend(), Config{}, nil)
		log := &recordingLogger{}
		h.log = log
		for _, doc := range []string{doc, strings.ReplaceAll(doc, soap.NS11, soap.NS12)} {
			raw := readBody(t, postSOAP(t, h, strings.ReplaceAll(doc, "LONG", long)))
			if i := strings.Index(raw, long[:2000]); i >= 0 {
				t.Errorf("%s: the reply has it in full: %.300s", name, raw[max(0, i-200):])
			}
		}
		for _, line := range log.Lines() {
			if i := strings.Index(line, long[:2000]); i >= 0 {
				t.Errorf("%s: the log has it in full: %.300s", name, line[max(0, i-200):])
			}
		}
	}
}
