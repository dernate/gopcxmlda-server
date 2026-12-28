//go:build gopcxmlda_capture

// Like those in literals_test.go, these tests need xmllint.

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/capture"
)

// checkRecorded runs check over the bodies and records given, as a run of the
// tests would have left them. A record's Body is the text itself here.
func checkRecorded(t *testing.T, records ...capture.Record) *report {
	t.Helper()
	dir := t.TempDir()
	names := map[string]string{"": ""}
	var index []byte
	for _, r := range records {
		if _, ok := names[r.Body]; !ok {
			names[r.Body] = "body-" + string(rune('a'+len(names)))
			if err := os.WriteFile(filepath.Join(dir, names[r.Body]), []byte(r.Body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if r.Method == "" {
			r.Method = "POST"
		}
		if r.Status == 0 {
			r.Status = 200
		}
		r.Body, r.Test = names[r.Body], "example.org/m/"+r.Test
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		index = append(append(index, line...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "index-1.jsonl"), index, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := check(t.Context(), dir, newLedger(known))
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func envelope11(body string) string {
	return `<e:Envelope xmlns:e="http://schemas.xmlsoap.org/soap/envelope/" xmlns:v="urn:v" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<e:Body>` + body + `</e:Body></e:Envelope>`
}

func readResponse(resultAttrs, value string) string {
	return envelope11(`<ReadResponse xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/"><ReadResult ` + resultAttrs +
		` RcvTime="2026-03-04T09:30:00Z" ReplyTime="2026-03-04T09:30:00Z" ServerState="running"/><RItemList><Items>` + value +
		`</Items></RItemList></ReadResponse>`)
}

// listed is a test that may get values of a vendor's type.
const listed = "server.TestTypesOfValues"

// TestCheck_NothingEscapes has recordings in which something is wrong that the
// schema has no say in, or that is not even validated.
func TestCheck_NothingEscapes(t *testing.T) {
	t.Chdir("../..")
	valid := readResponse("", "")
	for name, tc := range map[string]struct {
		record capture.Record
		kind   string // of the failure
	}{
		"envelope as text/plain":               {capture.Record{Body: valid, ContentType: "text/plain"}, "200 text/plain"},
		"the same with a status that has text": {capture.Record{Body: valid, ContentType: "text/plain", Status: 403}, "403 text/plain"},
		"envelope as JSON":                     {capture.Record{Body: valid, ContentType: "application/json", Method: "GET"}, "200 application/json"},
		"envelope without a type":              {capture.Record{Body: valid}, "200 no media type"},
		"nothing":                              {capture.Record{}, "200 without a body (POST request)"},
		"no body, but a type":                  {capture.Record{ContentType: "text/xml"}, "no body"},
		"JSON for a SOAP request":              {capture.Record{Body: "{}", ContentType: "application/json"}, "200 application/json"},
		"an unexpected status":                 {capture.Record{Body: "oops", ContentType: "text/plain", Status: 500}, "500 text/plain"},
		"an unexpected answer to GET":          {capture.Record{Body: "oops", ContentType: "text/plain", Status: 500, Method: "GET"}, "500 text/plain"},
		"empty Body":                           {capture.Record{Body: envelope11(""), ContentType: "text/xml"}, "SOAP 1.1 (empty Body)"},
		"a request as the reply":               {capture.Record{Body: envelope11(`<Read xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/"/>`), ContentType: "text/xml"}, "SOAP 1.1 Read"},
		"vendor type on ReadResult":            {capture.Record{Body: readResponse(`xsi:type="v:Nonsense"`, ""), ContentType: "text/xml"}, "SOAP 1.1 ReadResponse"},
		"SOAP 1.1 as SOAP 1.2":                 {capture.Record{Body: valid, ContentType: "application/soap+xml"}, "SOAP 1.1 ReadResponse"},
		"cut off without a reason":             {capture.Record{Body: valid[:len(valid)-20], ContentType: "text/xml"}, "SOAP 1.1 ReadResponse"},
	} {
		tc.record.Test = listed
		rep := checkRecorded(t, tc.record)
		if len(rep.invalid) != 1 || rep.invalid[0].kind != tc.kind || rep.expected != 0 {
			t.Errorf("%s: failures %+v, want one of kind %q", name, rep.invalid, tc.kind)
		}
	}
	for name, r := range map[string]capture.Record{
		"valid":                {Body: valid, ContentType: "text/xml; charset=utf-8"},
		"vendor type":          {Body: readResponse("", `<Value xsi:type="v:Thing"/>`), ContentType: "text/xml"},
		"vendor type in array": {Body: readResponse("", `<Value xsi:type="ArrayOfAnyType"><anyType xsi:type="v:Thing"/></Value>`), ContentType: "text/xml"},
		"health":               {Body: "{}", ContentType: "application/json", Method: "GET"},
		"wrong method":         {Body: "method not allowed", ContentType: "text/plain; charset=utf-8", Status: 405, Method: "PUT"},
	} {
		r.Test = listed
		if rep := checkRecorded(t, r); len(rep.invalid) > 0 {
			t.Errorf("%s: %+v", name, rep.invalid)
		}
	}
}

// TestCheck_SameBodyWithTwoTypes: it is one document, but everybody who got it
// counts when it comes to whether a finding covers it.
func TestCheck_SameBodyWithTwoTypes(t *testing.T) {
	t.Chdir("../..")
	body := readResponse("", `<Value xsi:type="v:Thing"/>`)
	for _, types := range [][]string{{"text/xml", "text/xml; charset=utf-8"}, {"text/xml; charset=utf-8", "text/xml"}} {
		rep := checkRecorded(t,
			capture.Record{Test: "server.TestNotListed", Body: body, ContentType: types[0]},
			capture.Record{Test: listed, Body: body, ContentType: types[1]})
		if len(rep.invalid) != 1 || len(rep.invalid[0].records) != 2 {
			t.Errorf("failures %+v, want one with both records", rep.invalid)
		}
	}
	valid := readResponse("", "")
	rep := checkRecorded(t, capture.Record{Body: valid, ContentType: "text/xml"}, capture.Record{Body: valid, ContentType: "text/xml; charset=utf-8"})
	if c := rep.soap["SOAP 1.1 ReadResponse"]; c == nil || *c != (count{responses: 2, distinct: 2, valid: 2}) || len(rep.invalid) > 0 {
		t.Errorf("a valid one: %+v, failures %+v", c, rep.invalid)
	}
}
