package main

import (
	"fmt"
	"strings"
	"time"
)

const (
	nsSOAP11 = "http://schemas.xmlsoap.org/soap/envelope/"
	nsSOAP12 = "http://www.w3.org/2003/05/soap-envelope"
	nsOPC    = "http://opcfoundation.org/webservices/XMLDA/1.0/"
	nsXSD    = "http://www.w3.org/2001/XMLSchema"
	nsXSI    = "http://www.w3.org/2001/XMLSchema-instance"

	// pingRate is the SubscriptionPingRate of every subscription outside
	// the -ping-cases, in milliseconds. A server drops a subscription that
	// it has not heard of for about this long.
	pingRate = 20000

	noHeader = "-" // for kase.action: send no SOAPAction header
)

// itemRef names an item as the operator gave it.
type itemRef struct{ Name, Path string }

// The roles an operator can supply an item for.
const (
	roleItem      = "item"
	roleAnalog    = "analog-item"
	roleWriteOnly = "writeonly-item"
	roleString    = "string-item"
	roleExtra     = "extra-item"
	roleAny       = "any item"
)

// vars is what a request is filled with. Each request is built twice, once
// with the real names for the server and once with placeholders for the
// result directory, so that the saved request never held a real name.
type vars struct {
	items         map[string]itemRef
	extra         []itemRef
	invented      string // an item name that cannot exist
	bogusHandle   string
	handle        string
	continuation  string
	serverNow     time.Time
	serverNowSure bool // the server told its clock
}

type kaseKind int

const (
	kindPlain     kaseKind = iota
	kindSubscribe          // may create a subscription
	kindUsesSub            // needs one
	kindCancel             // ends it
)

type kase struct {
	id, question, informs string

	op          string // the operation, for the SOAPAction
	action      string // instead of the SOAPAction that op has
	contentType string // instead of the usual one
	soap12      bool
	kind        kaseKind
	needs       string // the item role it needs
	needsCP     bool   // needs the continuation point of F01
	flag        string // the flag that allows it
	// lone marks a request that a healthy server may well answer with an
	// error page. Such cases are spread between ordinary ones, because two
	// error pages in a row stop the probe.
	lone bool

	payload func(v vars) string // the content of the SOAP Body
	header  string              // the content of the SOAP Header
	raw     string              // a whole request instead of payload
}

func (k kase) request(v vars) string {
	if k.raw != "" {
		return k.raw
	}
	ns := nsSOAP11
	if k.soap12 {
		ns = nsSOAP12
	}
	header := ""
	if k.header != "" {
		header = "<soap:Header>" + k.header + "</soap:Header>\n"
	}
	return `<?xml version="1.0" encoding="utf-8"?>` + "\n" +
		`<soap:Envelope xmlns:soap="` + ns + `" xmlns:xsi="` + nsXSI + `" xmlns:xsd="` + nsXSD + `">` + "\n" +
		header + "<soap:Body>\n" + k.payload(v) + "\n</soap:Body>\n</soap:Envelope>\n"
}

func soapAction(op string) string { return nsOPC + op }

// headers returns the request headers that belong to the case.
func (k kase) headers() (contentType, action string) {
	action = `"` + soapAction(k.op) + `"`
	contentType = "text/xml; charset=utf-8"
	if k.soap12 {
		contentType = "application/soap+xml; charset=utf-8; action=" + action
		action = ""
	}
	if k.contentType != "" {
		contentType = k.contentType
	}
	switch k.action {
	case "":
	case noHeader:
		action = ""
	default:
		action = `"` + k.action + `"`
	}
	return contentType, action
}

func fixed(s string) func(vars) string { return func(vars) string { return s } }

// names writes the attributes that identify an item.
func (r itemRef) names() string {
	s := `ItemName="` + escape(r.Name) + `"`
	if r.Path != "" {
		s = `ItemPath="` + escape(r.Path) + `" ` + s
	}
	return s
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func opc(op, attrs, content string) string {
	if attrs != "" {
		attrs = " " + attrs
	}
	return "<" + op + ` xmlns="` + nsOPC + `"` + attrs + ">" + content + "</" + op + ">"
}

func options(id, attrs string) string {
	return fmt.Sprintf(`<Options ClientRequestHandle="probe-%s" %s/>`, id, attrs)
}

const allOn = `ReturnErrorText="true" ReturnDiagnosticInfo="true" ReturnItemTime="true" ReturnItemPath="true" ReturnItemName="true"`
const allOff = `ReturnErrorText="false" ReturnDiagnosticInfo="false" ReturnItemTime="false" ReturnItemPath="false" ReturnItemName="false"`

func getStatus(id, attrs string) func(vars) string {
	return fixed(opc("GetStatus", strings.TrimSpace(`ClientRequestHandle="probe-`+id+`" `+attrs), ""))
}

// read builds a Read of the item with this role; "" is the invented item.
func read(id, role, opts, listAttrs, itemAttrs string) func(vars) string {
	return func(v vars) string {
		return opc("Read", "", options(id, opts)+attrsElem("ItemList", listAttrs)+
			readItem(v.item(role), "h1", itemAttrs)+"</ItemList>")
	}
}

func (v vars) item(role string) itemRef {
	if role == "" {
		return itemRef{Name: v.invented}
	}
	return v.items[role]
}

func attrsElem(name, attrs string) string {
	if attrs != "" {
		name += " " + attrs
	}
	return "<" + name + ">"
}

func readItem(r itemRef, handle, attrs string) string {
	return strings.TrimSpace(`<Items `+r.names()+` ClientItemHandle="`+handle+`" `+attrs) + "/>"
}

// subscribe builds a Subscribe. returnValues is the whole attribute, so
// that a case can leave it out; ping likewise.
func subscribe(id, returnValues, ping, listAttrs string, items func(v vars) string) func(vars) string {
	return func(v vars) string {
		return opc("Subscribe", strings.TrimSpace(returnValues+" "+ping),
			options(id, allOn)+attrsElem("ItemList", listAttrs)+items(v)+"</ItemList>")
	}
}

func one(role, attrs string) func(vars) string {
	return func(v vars) string { return readItem(v.item(role), "h1", attrs) }
}

func refresh(id, opts, attrs string, extraHandles bool) func(vars) string {
	return func(v vars) string {
		handles := "<ServerSubHandles>" + escape(v.handle) + "</ServerSubHandles>"
		if extraHandles {
			handles += "<ServerSubHandles>" + escape(v.bogusHandle) + "</ServerSubHandles>"
		}
		return opc("SubscriptionPolledRefresh", attrs, options(id, opts)+handles)
	}
}

func cancel(id string) func(vars) string {
	return func(v vars) string {
		return opc("SubscriptionCancel", `ServerSubHandle="`+escape(v.handle)+`" ClientRequestHandle="probe-`+id+`"`, "")
	}
}

func properties(id, role, attrs, names string) func(vars) string {
	return func(v vars) string {
		return opc("GetProperties", `ClientRequestHandle="probe-`+id+`" ReturnErrorText="true" `+attrs,
			`<ItemIDs `+v.item(role).names()+"/>"+names)
	}
}

func browse(id, attrs string) func(vars) string {
	return fixed(opc("Browse", `ClientRequestHandle="probe-`+id+`" ReturnErrorText="true" `+attrs, ""))
}

func propertyNames(names ...string) string {
	return "<PropertyNames>" + strings.Join(names, "</PropertyNames><PropertyNames>") + "</PropertyNames>"
}

// write is the only Write there is. It takes no item and no value: it
// always names the invented item. guardWrite checks that once more on the
// finished request.
func write(id, returnValues string) func(vars) string {
	return func(v vars) string {
		return opc("Write", returnValues, options(id, allOn)+
			`<ItemList><Items ItemName="`+escape(v.invented)+`" ClientItemHandle="h1"><Value xsi:type="xsd:int">0</Value></Items></ItemList>`)
	}
}

const (
	valuesYes = `ReturnValuesOnReply="true"`
	valuesNo  = `ReturnValuesOnReply="false"`
)

// allCases returns every case in the order of its number. A number is never
// given to another question, so that results of several servers and of
// several versions of the probe can be compared.
func allCases() []kase {
	ping := fmt.Sprintf(`SubscriptionPingRate="%d"`, pingRate)
	var cs []kase
	add := func(k kase) { cs = append(cs, k) }

	// A: SOAP 1.1 basics.
	add(kase{id: "A01", question: "GetStatus without LocaleID: shape, RevisedLocaleID, state, form of the timestamps", informs: "p.11, 36, 44", op: "GetStatus", payload: getStatus("A01", "")})
	add(kase{id: "A02", question: `GetStatus with LocaleID="": what does RevisedLocaleID say?`, informs: "p.11", op: "GetStatus", payload: getStatus("A02", `LocaleID=""`)})
	add(kase{id: "A03", question: "GetStatus with a LocaleID that is hardly supported (eu-ES): RevisedLocaleID?", informs: "p.11", op: "GetStatus", payload: getStatus("A03", `LocaleID="eu-ES"`)})
	add(kase{id: "A04", question: "No SOAPAction header: still answered?", informs: "p.97, SOAP 1.1 6.1.1", op: "GetStatus", action: noHeader, lone: true, payload: getStatus("A04", "")})
	add(kase{id: "A05", question: "SOAPAction of an operation that does not exist, GetStatus in the Body", informs: "p.97", op: "GetStatus", action: soapAction("NoSuchOperation"), lone: true, payload: getStatus("A05", "")})
	add(kase{id: "A06", question: "SOAPAction of Read, GetStatus in the Body: which one wins?", informs: "p.97", op: "GetStatus", action: soapAction("Read"), lone: true, payload: getStatus("A06", "")})
	add(kase{id: "A07", question: "Content-Type text/xml without charset", informs: "SOAP 1.1 6", op: "GetStatus", contentType: "text/xml", payload: getStatus("A07", "")})

	// B: SOAP 1.1 faults.
	add(kase{id: "B01", question: "Unknown operation: fault code and HTTP status", informs: "p.21", op: "NoSuchOperation", lone: true, payload: fixed(opc("NoSuchOperation", "", ""))})
	add(kase{id: "B02", question: "Empty SOAP Body: fault code and HTTP status", informs: "p.21", op: "GetStatus", lone: true, payload: fixed("")})
	add(kase{id: "B03", question: "Request that is not well-formed (GetStatus never closed)", informs: "p.21", op: "GetStatus", lone: true,
		raw: `<?xml version="1.0" encoding="utf-8"?>` + "\n" + `<soap:Envelope xmlns:soap="` + nsSOAP11 + `"><soap:Body><GetStatus xmlns="` + nsOPC + `"></soap:Body></soap:Envelope>`})
	add(kase{id: "B04", question: "Header with mustUnderstand=1 that no server can know", informs: "SOAP 1.1 4.2.3", op: "GetStatus", lone: true,
		header: `<p:Unknown xmlns:p="urn:realprobe:unknown-header" soap:mustUnderstand="1"/>`, payload: getStatus("B04", "")})
	add(kase{id: "B05", question: "PolledRefresh with an invented handle: E_NOSUBSCRIPTION as fault, or InvalidServerSubHandles?", informs: "p.64-65", op: "SubscriptionPolledRefresh",
		payload: func(v vars) string { v.handle = v.bogusHandle; return refresh("B05", allOn, "", false)(v) }})
	add(kase{id: "B06", question: "SubscriptionCancel with an invented handle: success or fault?", informs: "p.68", op: "SubscriptionCancel",
		payload: func(v vars) string { v.handle = v.bogusHandle; return cancel("B06")(v) }})

	// C: SOAP 1.2.
	add(kase{id: "C01", question: "GetStatus as SOAP 1.2: answered at all, and in which version?", informs: "decision on SOAP 1.2", op: "GetStatus", soap12: true, lone: true, payload: getStatus("C01", "")})
	add(kase{id: "C02", question: "Unknown operation as SOAP 1.2: where is the OPC code, which HTTP status?", informs: "decision on Subcode and HTTP 500", op: "NoSuchOperation", soap12: true, lone: true, payload: fixed(opc("NoSuchOperation", "", ""))})
	add(kase{id: "C03", question: "PolledRefresh with an invented handle as SOAP 1.2: where is E_NOSUBSCRIPTION, which HTTP status?", informs: "decision on Subcode and HTTP 500", op: "SubscriptionPolledRefresh", soap12: true, lone: true,
		payload: func(v vars) string { v.handle = v.bogusHandle; return refresh("C03", allOn, "", false)(v) }})

	// D: Read.
	add(kase{id: "D01", question: "Unknown item: ResultID on the item, or fault?", informs: "p.21, 50", op: "Read", payload: read("D01", "", allOn, "", "")})
	add(kase{id: "D02", question: "Empty ItemList: fault E_FAIL, or empty success?", informs: "p.47", op: "Read", payload: fixed(opc("Read", "", options("D02", allOn)+"<ItemList/>"))})
	add(kase{id: "D03", question: "One good and one unknown item together", informs: "p.21-22", op: "Read", needs: roleItem, payload: func(v vars) string {
		return opc("Read", "", options("D03", allOn)+"<ItemList>"+readItem(v.item(roleItem), "h1", "")+readItem(v.item(""), "h2", "")+"</ItemList>")
	}})
	add(kase{id: "D04", question: "All Return... options false: what is left in the answer?", informs: "p.34", op: "Read", needs: roleItem, payload: read("D04", roleItem, allOff, "", "")})
	add(kase{id: "D05", question: "All Return... options true: what is added? Blank DiagnosticInfo?", informs: "p.31, 34", op: "Read", needs: roleItem, payload: read("D05", roleItem, allOn, "", "")})
	add(kase{id: "D06", question: "No Options element at all: which defaults apply?", informs: "p.34", op: "Read", needs: roleItem, payload: func(v vars) string {
		return opc("Read", "", "<ItemList>"+readItem(v.item(roleItem), "h1", "")+"</ItemList>")
	}})
	add(kase{id: "D07", question: "MaxAge=0 (from the device): value and timestamp", informs: "p.48", op: "Read", needs: roleItem, payload: read("D07", roleItem, allOn, `MaxAge="0"`, "")})
	add(kase{id: "D08", question: "MaxAge=3600000 (from the cache): value and timestamp", informs: "p.48", op: "Read", needs: roleItem, payload: read("D08", roleItem, allOn, `MaxAge="3600000"`, "")})
	add(kase{id: "D09", question: "ReqType xsd:string on the analog item: converted, and in which form?", informs: "p.29", op: "Read", needs: roleAnalog, payload: read("D09", roleAnalog, allOn, "", `ReqType="xsd:string"`)})
	add(kase{id: "D10", question: "ReqType xsd:int on the analog item: rounded, cut off, or refused?", informs: "p.29", op: "Read", needs: roleAnalog, payload: read("D10", roleAnalog, allOn, "", `ReqType="xsd:int"`)})
	add(kase{id: "D11", question: "ReqType xsd:duration on the item (hardly possible): which code?", informs: "p.29, 38", op: "Read", needs: roleItem, payload: read("D11", roleItem, allOn, "", `ReqType="xsd:duration"`)})
	add(kase{id: "D12", question: "ReqType xsd:double on the string item: which code?", informs: "p.29, 38", op: "Read", needs: roleString, payload: read("D12", roleString, allOn, "", `ReqType="xsd:double"`)})
	add(kase{id: "D13", question: `ReqType="": canonical type, as p.29 says?`, informs: "p.29", op: "Read", needs: roleItem, payload: read("D13", roleItem, allOn, "", `ReqType=""`)})
	add(kase{id: "D14", question: "Write-only item: Value absent, or xsi:nil, with or without xsi:type?", informs: "p.49, decision to leave Value out", op: "Read", needs: roleWriteOnly, payload: read("D14", roleWriteOnly, allOn, "", "")})
	add(kase{id: "D15", question: "RequestDeadline one hour in the past: E_TIMEDOUT as fault or on the item?", informs: "p.34", op: "Read", needs: roleItem, payload: func(v vars) string {
		return read("D15", roleItem, `RequestDeadline="`+stamp(v.serverNow.Add(-time.Hour))+`" `+allOn, "", "")(v)
	}})
	add(kase{id: "D16", question: "Read of an unknown item with LocaleID eu-ES: RevisedLocaleID and error text", informs: "p.11, 22", op: "Read", payload: read("D16", "", `LocaleID="eu-ES" `+allOn, "", "")})
	add(kase{id: "D17", question: "All supplied readable items at once: how are numbers, times and strings written?", informs: "p.23-24, 32", op: "Read", needs: roleAny, payload: func(v vars) string {
		s, n := "", 0
		for _, role := range []string{roleItem, roleAnalog, roleString} {
			if r, ok := v.items[role]; ok {
				n++
				s += readItem(r, fmt.Sprintf("h%d", n), "")
			}
		}
		for _, r := range v.extra {
			n++
			s += readItem(r, fmt.Sprintf("h%d", n), "")
		}
		return opc("Read", "", options("D17", allOn)+"<ItemList>"+s+"</ItemList>")
	}})

	// E: subscriptions. Every Subscribe is followed by its cancel.
	sub := func(id, question, informs, needs, returnValues, listAttrs string, items func(vars) string) {
		add(kase{id: id, question: question, informs: informs, op: "Subscribe", kind: kindSubscribe, needs: needs,
			payload: subscribe(id, returnValues, ping, listAttrs, items)})
	}
	poll := func(id, question, informs string, payload func(vars) string) {
		add(kase{id: id, question: question, informs: informs, op: "SubscriptionPolledRefresh", kind: kindUsesSub, payload: payload})
	}
	end := func(id, of string) {
		add(kase{id: id, question: "Cancel of the subscription from " + of, informs: "p.67-68", op: "SubscriptionCancel", kind: kindCancel, payload: cancel(id)})
	}
	sub("E01", "Subscribe, ReturnValuesOnReply=true, no RequestedSamplingRate: which RevisedSamplingRate, and where?", "p.16, 57-60", roleItem, valuesYes, "", one(roleItem, ""))
	poll("E02", "First refresh after ReturnValuesOnReply=true: empty if nothing changed?", "p.12, 57", refresh("E02", allOn, "", false))
	poll("E03", "ReturnAllItems=true: value and timestamp of an unchanged item", "p.19-20, 63", refresh("E03", allOn, `ReturnAllItems="true"`, false))
	poll("E04", "Refresh with another LocaleID than the Subscribe: RevisedLocaleID, form of the values", "open point: locale of a refresh", refresh("E04", `LocaleID="eu-ES" `+allOn, `ReturnAllItems="true"`, false))
	poll("E05", "HoldTime in the past and WaitTime=0: answered at once, or E_INVALIDHOLDTIME?", "p.37, 62", func(v vars) string {
		return refresh("E05", allOn, `HoldTime="`+stamp(v.serverNow.Add(-time.Hour))+`" WaitTime="0"`, false)(v)
	})
	poll("E06", "One valid and one invented handle: InvalidServerSubHandles, and an Errors entry?", "p.64-65", refresh("E06", allOn, `ReturnAllItems="true"`, true))
	end("E07", "E01")
	sub("E08", "Subscribe, ReturnValuesOnReply=false: what does the answer still hold?", "p.57-60", roleItem, valuesNo, "", one(roleItem, ""))
	poll("E09", "First refresh after ReturnValuesOnReply=false: does it hold the initial value?", "p.12, decision on the first refresh", refresh("E09", allOn, "", false))
	poll("E10", "Second refresh right after it: empty if nothing changed?", "p.12", refresh("E10", allOn, "", false))
	end("E11", "E08")
	sub("E12", "Subscribe without ReturnValuesOnReply, which the schema requires: fault or tolerated?", "p.21, 56, open point", roleItem, "", "", one(roleItem, ""))
	end("E13", "E12")
	sub("E14", "RequestedSamplingRate=0 on the list: the fastest rate, S_UNSUPPORTEDRATE?", "p.16-17, 37", roleItem, valuesYes, `RequestedSamplingRate="0"`, one(roleItem, ""))
	end("E15", "E14")
	sub("E16", "RequestedSamplingRate=1 on the item, 1000 on the list: both RevisedSamplingRates, S_UNSUPPORTEDRATE?", "p.16-17, 37", roleItem, valuesYes, `RequestedSamplingRate="1000"`, one(roleItem, `RequestedSamplingRate="1"`))
	end("E17", "E16")
	sub("E18", "RequestedSamplingRate=86400000 (a day): accepted as it is?", "p.16-17, 37", roleItem, valuesYes, `RequestedSamplingRate="86400000"`, one(roleItem, ""))
	end("E19", "E18")
	sub("E20", "Deadband=10 on the analog item", "p.17, 57", roleAnalog, valuesYes, `Deadband="10"`, one(roleAnalog, ""))
	end("E21", "E20")
	sub("E22", "Deadband=10 on the string item: ignored or an error?", "p.17, 57, open point", roleString, valuesYes, `Deadband="10"`, one(roleString, ""))
	end("E23", "E22")
	sub("E24", "EnableBuffering=true, 500 ms, analog item", "p.18, 58", roleAnalog, valuesYes, `EnableBuffering="true" RequestedSamplingRate="500"`, one(roleAnalog, ""))
	poll("E25", "HoldTime two seconds ahead: does the answer hold several buffered values?", "p.18, 62-64", func(v vars) string {
		if !v.serverNowSure {
			// Without the server's clock a HoldTime could mean hours.
			return refresh("E25", allOn, `WaitTime="2000"`, false)(v)
		}
		return refresh("E25", allOn, `HoldTime="`+stamp(v.serverNow.Add(2*time.Second))+`" WaitTime="0"`, false)(v)
	})
	end("E26", "E24")
	sub("E27", "Subscribe to one good and one unknown item", "p.60", roleItem, valuesYes, "", func(v vars) string {
		return readItem(v.item(roleItem), "h1", "") + readItem(v.item(""), "h2", "")
	})
	end("E28", "E27")
	sub("E29", `Subscribe to the unknown item only: ServerSubHandle="", or a subscription?`, "p.60", "", valuesYes, "", one("", ""))
	end("E30", "E29")
	sub("E31", "Subscribe with an empty ItemList: fault E_FAIL?", "p.57", "", valuesYes, "", fixed(""))
	end("E32", "E31")
	add(kase{id: "E33", question: "Subscribe without SubscriptionPingRate: accepted, anything reported?", informs: "p.57", op: "Subscribe", kind: kindSubscribe, needs: roleItem, flag: "ping-cases",
		payload: subscribe("E33", valuesYes, "", "", one(roleItem, ""))})
	end("E34", "E33")
	add(kase{id: "E35", question: "Subscribe with SubscriptionPingRate=3600000 (an hour): accepted, anything reported?", informs: "p.57, decision on the longest ping rate", op: "Subscribe", kind: kindSubscribe, needs: roleItem, flag: "ping-cases",
		payload: subscribe("E35", valuesYes, `SubscriptionPingRate="3600000"`, "", one(roleItem, ""))})
	end("E36", "E35")

	// F: Browse and GetProperties.
	add(kase{id: "F01", question: "Browse of the root with MaxElementsReturned=2: MoreElements, ContinuationPoint", informs: "p.70-73", op: "Browse", payload: browse("F01", `MaxElementsReturned="2"`)})
	add(kase{id: "F02", question: "The same Browse with the ContinuationPoint of F01", informs: "p.70", op: "Browse", needsCP: true, payload: func(v vars) string {
		return browse("F02", `MaxElementsReturned="2" ContinuationPoint="`+escape(v.continuation)+`"`)(v)
	}})
	add(kase{id: "F03", question: "Browse with an invented ContinuationPoint: E_INVALIDCONTINUATIONPOINT?", informs: "p.70, 74", op: "Browse", payload: browse("F03", `MaxElementsReturned="2" ContinuationPoint="realprobe-invented"`)})
	add(kase{id: "F04", question: "Browse of an unknown ItemName: which fault, or an empty success?", informs: "p.74", op: "Browse", payload: func(v vars) string {
		return browse("F04", `MaxElementsReturned="2" ItemName="`+escape(v.invented)+`"`)(v)
	}})
	add(kase{id: "F05", question: "GetProperties, ReturnAllProperties, no values: names, vendor properties and their namespace", informs: "p.39, 76-78", op: "GetProperties", needs: roleItem, payload: properties("F05", roleItem, `ReturnAllProperties="true" ReturnPropertyValues="false"`, "")})
	add(kase{id: "F06", question: "GetProperties, ReturnAllProperties, with values", informs: "p.39-42, 77", op: "GetProperties", needs: roleItem, payload: properties("F06", roleItem, `ReturnAllProperties="true" ReturnPropertyValues="true"`, "")})
	add(kase{id: "F07", question: "Named standard properties with values, analog item: is there an EU range?", informs: "p.40-42, deadband without a range", op: "GetProperties", needs: roleAnalog,
		payload: properties("F07", roleAnalog, `ReturnPropertyValues="true"`, propertyNames("dataType", "value", "quality", "accessRights", "euType", "highEU", "lowEU"))})
	add(kase{id: "F08", question: "Named property value without ReturnPropertyValues: name only?", informs: "p.77", op: "GetProperties", needs: roleItem, payload: properties("F08", roleItem, `ReturnPropertyValues="false"`, propertyNames("value", "dataType"))})
	add(kase{id: "F09", question: "Unknown property names, in the OPC and in a foreign namespace: E_INVALIDPID?", informs: "p.76-79", op: "GetProperties", needs: roleItem,
		payload: properties("F09", roleItem, `ReturnPropertyValues="true"`, propertyNames("noSuchProperty")+`<PropertyNames xmlns:p="urn:realprobe:unknown-properties">p:noSuchProperty</PropertyNames>`)})
	add(kase{id: "F10", question: "GetProperties of an unknown item: ResultID on the list, or fault?", informs: "p.78", op: "GetProperties", payload: properties("F10", "", `ReturnAllProperties="true"`, "")})

	// G: Write, to the invented item only.
	g := func(id, question, informs, returnValues string) {
		add(kase{id: id, question: question, informs: informs, op: "Write", flag: "write-unknown-item", payload: write(id, returnValues)})
	}
	g("G01", "Write to the invented item, ReturnValuesOnReply=false: ResultID or fault?", "p.51-55", valuesNo)
	g("G02", "The same with ReturnValuesOnReply=true", "p.51-55", valuesYes)
	g("G03", "The same without ReturnValuesOnReply, which the schema requires", "p.21, 51, open point", "")
	return cs
}
