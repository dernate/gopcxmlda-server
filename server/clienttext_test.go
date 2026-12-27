package server

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// goWording is what gives an error text away as Go's: names of packages
// and functions, and the reference time of its date layouts.
var goWording = regexp.MustCompile(`strconv|parsing time|parsing (?:&#34;|")|invalid syntax|(?:xmlda|soap|xml|server|encoding|time): |2006|EOF error|\*?xmlda\.|\bnil\b|%!`)

var clientTexts = regexp.MustCompile(`(?s)<(?:faultstring|DiagnosticInfo|Text)>(.*?)</`)

// TestUnreadableRequests_AreExplainedInProtocolTerms goes through what a
// client can get wrong. It is told which attribute or element that was and
// what belongs there; how Go puts it is in the log, for a request refused
// as a whole. Items are not logged, because their values are process data.
func TestUnreadableRequests_AreExplainedInProtocolTerms(t *testing.T) {
	const itemList = `<ItemList><Items ItemName="A"/></ItemList>`
	const diag = `<Options ReturnDiagnosticInfo="true"/>`
	value := func(typ, text string) string {
		return opElement("Write", `ReturnValuesOnReply="true"`, diag+`<ItemList><Items ItemName="A"><Value xsi:type="`+typ+`">`+text+`</Value></Items></ItemList>`)
	}
	item := func(attr string) string {
		return opElement("Subscribe", `ReturnValuesOnReply="true"`, diag+`<ItemList><Items ItemName="A" `+attr+`/></ItemList>`)
	}
	poll := func(attr string) string { return opElement("SubscriptionPolledRefresh", attr, "") }
	for _, tc := range []struct {
		body string
		want string // parts of the text, separated by |
		item bool   // the item is refused, not the request
	}{
		{body: "<a", want: "malformed request: |line 1|unexpected EOF"},
		{body: "<a></b>", want: "line 1|closed by"},
		{body: "<a x=1/>", want: "line 1|attribute value"},
		{body: "<a>&foo;</a>", want: "foo"},
		{body: "", want: "no root element"},
		{body: `<?xml version="1.1"?><a/>`, want: "malformed request: unsupported version|1.1"},
		{body: `<?xml version="1.0" encoding="x"?><a/>`, want: "unsupported character encoding|x"},
		{body: strings.Repeat("<a>", 100), want: "nesting|64"},
		{body: soapEnvelopeOpen + `<Read xmlns="` + xmlda.Namespace + `"/><Read/>` + soapEnvelopeClose, want: "additional element in Body"},

		{body: opElement("Read", `MaxAge="z"`, itemList), want: "invalid Read request: |MaxAge|z|xsd:int|not an integer"},
		{body: opElement("Read", `MaxAge="99999999999"`, itemList), want: "MaxAge|99999999999|out of range"},
		{body: opElement("Read", `ReqType="q:z"`, itemList), want: "ReqType|q:z|unbound prefix"},
		{body: opElement("Read", "", `<Options ReturnErrorText="z"/>`+itemList), want: "Options|ReturnErrorText|z|not a boolean"},
		{body: opElement("Read", "", `<Options ClientRequestHandle="z" ReturnItemTime="z"/>`+itemList), want: "ReturnItemTime|z|not a boolean"},
		{body: opElement("Read", "", `<Options RequestDeadline="z"/>`+itemList), want: "RequestDeadline|z|xsd:dateTime"},
		{body: opElement("Read", "", `<Options RequestDeadline="2024-13-01T00:00:00Z"/>`+itemList), want: "RequestDeadline|2024-13-01T00:00:00Z|no such date"},
		{body: opElement("Browse", `MaxElementsReturned="z"`, ""), want: "MaxElementsReturned|z|not an integer"},
		{body: opElement("GetProperties", `ReturnErrorText="z"`, "<ItemIDs/>"), want: "ReturnErrorText|z|not a boolean"},
		{body: opElement("Write", `ReturnValuesOnReply="z"`, itemList), want: "ReturnValuesOnReply|z|not a boolean"},
		{body: opElement("Subscribe", `SubscriptionPingRate="z"`, itemList), want: "SubscriptionPingRate|z|not an integer"},
		{body: poll(`HoldTime="z"`), want: "HoldTime|z|xsd:dateTime"},
		{body: poll(`WaitTime="z"`), want: "WaitTime|z|not an integer"},
		{body: poll(`ReturnAllItems="z"`), want: "ReturnAllItems|z|not a boolean"},

		{item: true, body: value("xsd:int", "z"), want: "Value|xsd:int|z|not an integer"},
		{item: true, body: value("xsd:unsignedByte", "300"), want: "Value|300|out of range"},
		{item: true, body: value("xsd:boolean", "z"), want: "Value|xsd:boolean|z|not a boolean"},
		{item: true, body: value("xsd:double", "z"), want: "Value|xsd:double|z|not a number"},
		{item: true, body: value("xsd:dateTime", "z"), want: "Value|xsd:dateTime|z"},
		{item: true, body: value("xsd:date", "z"), want: "Value|xsd:date|z"},
		{item: true, body: value("xsd:time", "z"), want: "Value|xsd:time|z"},
		{item: true, body: value("xsd:base64Binary", "%"), want: "Value|xsd:base64Binary"},
		{item: true, body: value("ArrayOfInt", "<int>z</int>"), want: "Value|ArrayOfInt|element 0|z|not an integer"},
		{item: true, body: item(`MaxAge="z"`), want: "MaxAge|z|xsd:int"},
		{item: true, body: item(`Deadband="z"`), want: "Deadband|z|xsd:float"},
		{item: true, body: item(`RequestedSamplingRate="z"`), want: "RequestedSamplingRate|z|xsd:int"},
		{item: true, body: item(`EnableBuffering="z"`), want: "EnableBuffering|z|xsd:boolean"},
	} {
		log := &recordingLogger{}
		h, err := New(Deps{Backend: amplifyingBackend(), Logger: log}, Config{})
		if err != nil {
			t.Fatal(err)
		}
		raw := readBody(t, postSOAP(t, h, tc.body))
		_ = h.Shutdown(context.Background())
		var texts []string
		for _, m := range clientTexts.FindAllStringSubmatch(raw, -1) {
			texts = append(texts, m[1])
		}
		text := strings.Join(texts, "\n")
		for part := range strings.SplitSeq(tc.want, "|") {
			if !strings.Contains(text, part) {
				t.Errorf("%q is not in the text: %s", part, text)
			}
		}
		if m := goWording.FindString(text); m != "" {
			t.Errorf("the text has %q in it: %s", m, text)
		}
		lines := strings.Join(log.Lines(), "\n")
		if logged := strings.Contains(lines, "WARN the request could not be read"); logged == tc.item {
			t.Errorf("logged: %v for %s", lines, text)
		}
		if strings.Contains(tc.want, "WaitTime") && !strings.Contains(lines, "strconv.ParseInt") {
			t.Errorf("the log lacks the original error: %s", lines)
		}
	}
}
