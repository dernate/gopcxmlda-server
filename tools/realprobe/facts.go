package main

import (
	"fmt"
	"strings"
)

// facts reads what the summary shows from an answer that is already
// redacted, so that nothing can get into the summary that is not in the
// saved answer either.
type facts struct {
	soap  string   // version of the answer's envelope
	codes []string // fault code and ResultIDs
	list  []string
}

const maxListed = 6

func (f *facts) add(format string, a ...any) { f.list = append(f.list, fmt.Sprintf(format, a...)) }

const maxShown = 160 // characters of one value in the summary

func shown(v string, ok bool) string {
	if !ok {
		return "absent"
	}
	if v == "" {
		return `""`
	}
	if c := []rune(v); len(c) > maxShown {
		return string(c[:maxShown]) + "..."
	}
	return v
}

// clark writes a QName with a short name for its namespace.
func clark(n *node, q string) string {
	prefix, local := splitName(strings.TrimSpace(q))
	uri, ok := n.resolve(prefix)
	switch {
	case !ok:
		return local + " (prefix undeclared)"
	case uri == nsOPC:
		return "opc:" + local
	case uri == nsSOAP11 || uri == nsSOAP12:
		return "soap:" + local
	case uri == nsXSD:
		return "xsd:" + local
	case uri == "":
		return local + " (no namespace)"
	case strings.HasPrefix(uri, "urn:withheld:"):
		return "vendor:" + local
	}
	return "{" + uri + "}" + local
}

func extract(d *document) facts {
	f := facts{soap: "none"}
	if d == nil {
		return f
	}
	switch {
	case d.root.local == "Envelope" && d.root.ns == nsSOAP11:
		f.soap = "1.1"
	case d.root.local == "Envelope" && d.root.ns == nsSOAP12:
		f.soap = "1.2"
	default:
		f.add("root element {%s}%s", d.root.ns, d.root.local)
		return f
	}
	if h := d.root.child("Header"); h != nil && len(h.kids) > 0 {
		f.add("header blocks: %d", len(h.kids))
	}
	b := d.body()
	switch {
	case b == nil:
		f.add("empty Body")
		return f
	case b.local == "Fault":
		f.fault(b)
		return f
	}
	f.add("answer %s", b.local)
	if b.ns != nsOPC {
		f.add("answer in namespace %q", b.ns)
	}
	f.reply(b)
	return f
}

func (f *facts) fault(b *node) {
	code := func(where string, n *node) {
		if n != nil {
			f.codes = append(f.codes, fmt.Sprintf("fault %s (in %s)", clark(n, n.text), where))
		}
	}
	text := ""
	if c := b.child("faultcode"); c != nil {
		code("faultcode", c)
		text = b.child("faultstring").textOr("")
		f.add("detail %s", presence(b.child("detail")))
	} else {
		c := b.child("Code")
		code("Code/Value", c.child("Value"))
		for s, where := c.child("Subcode"), "Code/Subcode/Value"; s != nil; s, where = s.child("Subcode"), "deeper Subcode" {
			code(where, s.child("Value"))
		}
		t := b.child("Reason").child("Text")
		text = t.textOr("")
		lang, ok := t.attr("lang")
		f.add("Reason xml:lang %s", shown(lang, ok))
		f.add("Detail %s", presence(b.child("Detail")))
	}
	if len(f.codes) == 0 {
		f.codes = append(f.codes, "fault without a code")
	}
	f.add("text %q", shown(text, true))
	if m := reOPCCode.FindString(text); m != "" {
		f.add("code %s in the text", m)
	}
}

func (n *node) textOr(other string) string {
	if n == nil {
		return other
	}
	return n.text
}

func presence(n *node) string {
	switch {
	case n == nil:
		return "absent"
	case strings.TrimSpace(n.text) == "" && len(n.kids) == 0 && !n.hasOpaque:
		return "empty"
	}
	return "present"
}

func (f *facts) result(where string, n *node) {
	if v, ok := n.attr("ResultID"); ok {
		f.codes = append(f.codes, where+" "+clark(n, v))
	}
}

func (f *facts) reply(b *node) {
	for _, k := range b.kids {
		if state, ok := k.attr("ServerState"); ok {
			rcv, ok1 := k.attr("RcvTime")
			loc, ok2 := k.attr("RevisedLocaleID")
			f.add("ServerState %s", state)
			f.add("RevisedLocaleID %s", shown(loc, ok2))
			f.add("RcvTime %s", shown(rcv, ok1))
		}
	}
	for _, name := range []string{"ServerSubHandle", "DataBufferOverflow", "MoreElements", "ContinuationPoint"} {
		if v, ok := b.attr(name); ok || strings.HasPrefix(b.local, "Subscribe") && name == "ServerSubHandle" {
			f.add("%s %s", name, shown(v, ok))
		}
	}
	if s := b.child("Status"); s != nil {
		start, ok := s.attr("StartTime")
		f.add("StartTime %s", shown(start, ok))
		ver, ok := s.attr("ProductVersion")
		f.add("ProductVersion %s", shown(ver, ok))
		f.add("VendorInfo %s, StatusInfo %s", presence(s.child("VendorInfo")), presence(s.child("StatusInfo")))
		var locales []string
		for _, l := range s.children("SupportedLocaleIDs") {
			locales = append(locales, shown(l.text, true))
		}
		f.add("SupportedLocaleIDs [%s]", strings.Join(locales, " "))
		f.add("SupportedInterfaceVersions %d", len(s.children("SupportedInterfaceVersions")))
	}
	if n := len(b.children("InvalidServerSubHandles")); n > 0 {
		f.add("InvalidServerSubHandles %d", n)
	}

	lists := b.children("RItemList")
	if strings.HasSuffix(b.local, "RefreshResponse") {
		f.add("RItemList %d", len(lists))
	} else if len(lists) == 0 && (b.local == "ReadResponse" || b.local == "SubscribeResponse" || b.local == "WriteResponse") {
		f.add("RItemList absent")
	}
	for _, l := range lists {
		if v, ok := l.attr("RevisedSamplingRate"); ok || b.local == "SubscribeResponse" {
			f.add("list RevisedSamplingRate %s", shown(v, ok))
		}
		items := l.children("Items")
		f.add("items %d", len(items))
		for i, it := range items {
			if i == maxListed {
				f.add("...")
				break
			}
			f.item(i+1, it)
		}
	}
	f.browse(b)
	for i, l := range b.children("PropertyLists") {
		where := fmt.Sprintf("list%d", i+1)
		f.result(where, l)
		f.properties(where, l.children("Properties"))
	}
	if errs := b.children("Errors"); len(errs) > 0 {
		var ids []string
		for _, e := range errs {
			id, _ := e.attr("ID")
			t := "without Text"
			if e.child("Text") != nil {
				t = "with Text"
			}
			ids = append(ids, clark(e, id)+" "+t)
		}
		f.add("Errors [%s]", strings.Join(ids, ", "))
	} else {
		f.add("Errors absent")
	}
}

func (f *facts) item(i int, n *node) {
	where := fmt.Sprintf("item%d", i)
	var parts []string
	if v, ok := n.attr("RevisedSamplingRate"); ok {
		parts = append(parts, "RevisedSamplingRate "+shown(v, ok))
	}
	if iv := n.child("ItemValue"); iv != nil {
		n = iv
	} else if n.parent != nil && n.parent.parent != nil && n.parent.parent.local == "SubscribeResponse" {
		parts = append(parts, "ItemValue absent")
	}
	f.result(where, n)
	parts = append(parts, "Value "+value(n.child("Value")))
	if q := n.child("Quality"); q == nil {
		parts = append(parts, "Quality absent")
	} else {
		v, ok := q.attr("QualityField")
		parts = append(parts, "Quality "+shown(v, ok))
	}
	ts, ok := n.attr("Timestamp")
	parts = append(parts, "Timestamp "+shown(ts, ok))
	for _, a := range []string{"ItemName", "ItemPath", "ClientItemHandle", "ValueTypeQualifier"} {
		if v, ok := n.attr(a); ok {
			parts = append(parts, a+" "+shown(v, ok))
		}
	}
	if d := n.child("DiagnosticInfo"); d != nil {
		parts = append(parts, "DiagnosticInfo "+presence(d))
	}
	f.add("%s: %s", where, strings.Join(parts, ", "))
}

func value(n *node) string {
	if n == nil {
		return "absent"
	}
	t, typed := n.attr("type")
	if typed {
		t = clark(n, t)
	} else {
		t = "untyped"
	}
	if v, ok := n.attr("nil"); ok && (v == "true" || v == "1") {
		return "xsi:nil " + t
	}
	if len(n.kids) > 0 {
		return fmt.Sprintf("%s with %d elements, first %s", t, len(n.kids), shown(n.kids[0].text, true))
	}
	return t + " " + shown(n.text, true)
}

func (f *facts) browse(b *node) {
	if b.local != "BrowseResponse" {
		return
	}
	els := b.children("Elements")
	items, branches, noName := 0, 0, 0
	for _, e := range els {
		if v, _ := e.attr("IsItem"); v == "true" || v == "1" {
			items++
		}
		if v, _ := e.attr("HasChildren"); v == "true" || v == "1" {
			branches++
		}
		if _, ok := e.attr("ItemName"); !ok {
			noName++
		}
	}
	more := ""
	if n := b.countOpaque; n > 0 {
		more = fmt.Sprintf(" and %d not shown", n)
	}
	f.add("Elements %d%s (IsItem %d, HasChildren %d, without ItemName %d)", len(els), more, items, branches, noName)
}

func (f *facts) properties(where string, ps []*node) {
	std, vendor, values := 0, 0, 0
	how := map[string]int{}
	var results []string
	for _, p := range ps {
		name, _ := p.attr("Name")
		prefix, local := splitName(name)
		uri, declared := p.resolve(prefix)
		ns := "vendor namespace"
		switch {
		case !declared:
			ns = "undeclared prefix"
		case uri == nsOPC:
			ns = "OPC namespace"
		case uri == "":
			ns = "no namespace"
		}
		if standardProperties[local] {
			std++
			how["standard in "+ns]++
		} else {
			vendor++
			how["other in "+ns]++
		}
		if p.child("Value") != nil {
			values++
		}
		if v, ok := p.attr("ResultID"); ok && len(results) < maxListed {
			results = append(results, local+" "+clark(p, v))
		}
	}
	f.add("%s: properties %d (standard %d, other %d, with Value %d)", where, len(ps), std, vendor, values)
	for _, k := range sortedKeys(how) {
		f.add("%s: %d", k, how[k])
	}
	if len(ps) <= 8 {
		for _, p := range ps {
			name, _ := p.attr("Name")
			f.add("%s = %s", name, value(p.child("Value")))
		}
	}
	for _, r := range results {
		f.codes = append(f.codes, "property "+r)
	}
}
