package main

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// redactor turns answers into what may leave the plant. It works by
// allowing: an attribute or text that it does not know as harmless is
// replaced. Every replacement is stable within a run, so "ITEM1" is the
// same item in every file.
type redactor struct {
	maskValues        bool
	keepBrowseNames   bool
	keepPropertyNames bool

	secrets []secret
	known   map[string]string            // exact value (lower case) -> placeholder
	numbers map[string]map[string]string // kind -> value -> placeholder
}

// secret is a string that must not appear in the result.
type secret struct {
	value, placeholder string
	re                 *regexp.Regexp
	// soft secrets are guesses, such as one word of the vendor's name. They
	// are replaced in free text, but the leak check does not insist on them.
	soft bool
}

func newRedactor() *redactor {
	return &redactor{known: map[string]string{}, numbers: map[string]map[string]string{}}
}

// genericWords are parts of names that say nothing about a plant and that
// the texts of a server are full of.
var genericWords = wordSet(`access address array base between client code condition config connection
	could data default device does error exception expected failed failure fault field foundation found
	handle have input integer interface internal invalid item items limit list local localhost message
	method name names null object operation output parameter path plant point port process property quality
	range read reason request requested response result root running server service simulation soap some
	state status string subscription success supported system table text that there this time type unit
	unknown value values version webservices when with write xmlda opcxmlda opcfoundation xmlsoap from
	valid specified supplied available double float boolean demo test services message`)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

func (r *redactor) addSecret(value, placeholder string, soft bool) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) < 3 {
		return // Handled where such a name can stand, see known.
	}
	for _, v := range []string{value, url.QueryEscape(value), url.PathEscape(value)} {
		dup := false
		for _, s := range r.secrets {
			dup = dup || strings.EqualFold(s.value, v)
		}
		if !dup {
			r.secrets = append(r.secrets, secret{v, placeholder, regexp.MustCompile("(?i)" + regexp.QuoteMeta(v)), soft})
		}
	}
	sort.SliceStable(r.secrets, func(i, j int) bool { return len(r.secrets[i].value) > len(r.secrets[j].value) })
}

// addName records an item name or path that the operator gave.
func (r *redactor) addName(value, placeholder string) string {
	if value == "" {
		return ""
	}
	key := strings.ToLower(value)
	if p, ok := r.known[key]; ok {
		return p
	}
	r.known[key] = placeholder
	r.addSecret(value, placeholder, false)
	r.addWords(value, placeholder+"-PART", 4)
	return placeholder
}

func (r *redactor) addWords(value, placeholder string, min int) {
	for _, w := range strings.FieldsFunc(value, func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '_' && c != '-'
	}) {
		if utf8.RuneCountInString(w) >= min && !genericWords[strings.ToLower(w)] {
			r.addSecret(w, placeholder, true)
		}
	}
}

// addURL records everything that the server's address consists of.
func (r *redactor) addURL(u *url.URL) {
	r.addSecret(u.String(), "URL", false)
	r.addSecret(u.Host, "HOST", false)
	host := u.Hostname()
	r.addSecret(host, "HOST", false)
	if net.ParseIP(host) == nil {
		if first, domain, ok := strings.Cut(host, "."); ok {
			r.addSecret(first, "HOST", false)
			if strings.Contains(domain, ".") {
				r.addSecret(domain, "DOMAIN", false)
			}
		}
	}
	if len(u.Path) > 4 {
		r.addSecret(strings.Trim(u.Path, "/"), "URLPATH", false)
	}
	r.addSecret(u.RawQuery, "URLQUERY", false)
}

// learnVendor records what GetStatus says about the vendor.
func (r *redactor) learnVendor(d *document) {
	b := d.body()
	if b == nil {
		return
	}
	st := b.child("Status")
	for _, e := range []string{"VendorInfo", "StatusInfo"} {
		if n := st.child(e); n != nil {
			t := strings.TrimSpace(n.text)
			if utf8.RuneCountInString(t) >= 6 {
				r.addSecret(t, "VENDORSTRING", true)
			}
			if e == "VendorInfo" {
				r.addWords(t, "VENDORWORD", 4)
			}
		}
	}
	if v, ok := st.attr("ProductVersion"); ok && len(v) >= 5 {
		r.addSecret(v, "VERSION", true)
	}
}

// number gives value a stable placeholder of this kind.
func (r *redactor) number(kind, value string) string {
	if value == "" {
		return ""
	}
	m := r.numbers[kind]
	if m == nil {
		m = map[string]string{}
		r.numbers[kind] = m
	}
	p, ok := m[value]
	if !ok {
		p = fmt.Sprintf("%s%d", kind, len(m)+1)
		m[value] = p
	}
	return p
}

func (r *redactor) name(kind, value string) string {
	if p, ok := r.known[strings.ToLower(value)]; ok {
		return p
	}
	return r.number(kind, value)
}

func isWordRune(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }

// find returns the places where s stands in text. A short secret counts
// only as a whole word, or "opc" would be found in "opcfoundation".
func (s secret) find(text string) [][]int {
	var out [][]int
	for _, m := range s.re.FindAllStringIndex(text, -1) {
		if len(s.value) < 8 {
			before, _ := utf8.DecodeLastRuneInString(text[:m[0]])
			after, _ := utf8.DecodeRuneInString(text[m[1]:])
			if (m[0] > 0 && isWordRune(before)) || (m[1] < len(text) && isWordRune(after)) {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

var (
	reURL     = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.\-]*://[^\s<>"']+`)
	reIPv4    = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)
	reIPv6    = regexp.MustCompile(`[0-9A-Fa-f]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f.]*(%\w+)?`)
	reWinPath = regexp.MustCompile(`(?i)(\b[a-z]:\\|\\\\)[^\s<>"']*`)
	reMail    = regexp.MustCompile(`[\w.+\-]+@[\w.\-]+`)
	reDotted  = regexp.MustCompile(`\b[A-Za-z_][\w\-]+(\.[A-Za-z_][\w\-]+)+\b`)
)

// scrub cleans a text that may say anything.
func (r *redactor) scrub(s string) string {
	for _, sec := range r.secrets {
		m := sec.find(s)
		for i := len(m) - 1; i >= 0; i-- {
			s = s[:m[i][0]] + sec.placeholder + s[m[i][1]:]
		}
	}
	s = reURL.ReplaceAllStringFunc(s, func(u string) string {
		if knownNamespace(u) {
			return u
		}
		return "URL"
	})
	s = reMail.ReplaceAllString(s, "MAILADDRESS")
	s = reWinPath.ReplaceAllString(s, "FILEPATH")
	s = reIPv4.ReplaceAllString(s, "IPADDRESS")
	return reIPv6.ReplaceAllStringFunc(s, func(a string) string {
		if len(a) > 2 && net.ParseIP(strings.SplitN(a, "%", 2)[0]) != nil {
			return "IPADDRESS"
		}
		return a
	})
}

// freeText cleans the text of a fault or an error. Of a stack trace only
// the first line stays.
func (r *redactor) freeText(s string) string {
	s = strings.TrimSpace(s)
	first, _, more := strings.Cut(s, "\n")
	first = r.scrub(strings.TrimSpace(first))
	first = reDotted.ReplaceAllStringFunc(first, func(d string) string {
		if knownNamespace("http://"+d) || strings.HasPrefix(d, "System.") || strings.HasPrefix(d, "java.") {
			return d
		}
		return "DOTTEDNAME"
	})
	if c := []rune(first); len(c) > 300 {
		first, more = string(c[:300]), true
	}
	if more {
		first += " [rest withheld]"
	}
	return first
}

func withheld(s string) string {
	if s == "" {
		return ""
	}
	if strings.TrimSpace(s) == "" {
		return "[blank]"
	}
	return fmt.Sprintf("[withheld, %d characters]", utf8.RuneCountInString(s))
}

var knownPrefixes = []string{
	"http://schemas.xmlsoap.org/", "http://www.w3.org/", "http://opcfoundation.org/",
	"http://schemas.microsoft.com/", "urn:realprobe:",
}

func knownNamespace(uri string) bool {
	for _, p := range knownPrefixes {
		if strings.HasPrefix(uri, p) {
			return true
		}
	}
	return uri == ""
}

var (
	reNumber   = regexp.MustCompile(`^\s*[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?\s*$`)
	reDateTime = regexp.MustCompile(`^\s*-?\d{4,}-\d\d-\d\d(T\d\d:\d\d:\d\d([.,]\d+)?)?(Z|[+-]\d\d:\d\d)?\s*$`)
	reTime     = regexp.MustCompile(`^\s*\d\d:\d\d:\d\d([.,]\d+)?(Z|[+-]\d\d:\d\d)?\s*$`)
	reDuration = regexp.MustCompile(`^\s*-?P[0-9YMDTHS.]+\s*$`)
	reZone     = regexp.MustCompile(`(Z|[+-]\d\d:\d\d)\s*$`)
	reLocale   = regexp.MustCompile(`^([A-Za-z]{1,8}(-[A-Za-z0-9]{1,8}){0,3})?$`)
	reCode     = regexp.MustCompile(`^[ES]_[A-Z0-9_]+$`)
	reOurs     = regexp.MustCompile(`^(probe-[A-Z][0-9]+|h[0-9]+)$`)
	reOPCCode  = regexp.MustCompile(`\b[ES]_[A-Z]{3,}[A-Z0-9_]*\b`)
)

// maskValue keeps the form of a value and hides its content: a digit
// becomes 9, a letter x. What belongs to the form stays: sign, exponent,
// punctuation, time zone, INF and NaN.
func maskValue(s string) string {
	switch t := strings.TrimSpace(s); {
	case t == "INF" || t == "-INF" || t == "NaN":
		return s
	case t == "true" || t == "false":
		return "[true or false]"
	case reNumber.MatchString(s):
		if i := strings.IndexAny(s, "eE"); i >= 0 {
			return maskRunes(s[:i], "") + s[i:i+1] + maskRunes(s[i+1:], "")
		}
		return maskRunes(s, "")
	case reDateTime.MatchString(s) || reTime.MatchString(s):
		zone := len(s)
		if m := reZone.FindStringIndex(s); m != nil && strings.Contains(s, ":") {
			zone = m[0]
		}
		return maskRunes(s[:zone], "T") + s[zone:]
	case reDuration.MatchString(s):
		return maskRunes(s, "PYMDTHS")
	}
	return maskRunes(s, "")
}

func maskRunes(s, keep string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case strings.ContainsRune(keep, c):
			return c
		case unicode.IsDigit(c):
			return '9'
		case unicode.IsLetter(c):
			return 'x'
		}
		return c
	}, s)
}

func isLiteral(s string) bool {
	switch strings.TrimSpace(s) {
	case "", "INF", "-INF", "NaN", "true", "false":
		return true
	}
	return reNumber.MatchString(s) || reDateTime.MatchString(s) || reTime.MatchString(s) || reDuration.MatchString(s)
}

func (r *redactor) value(s string) string {
	if r.maskValues {
		return maskValue(s)
	}
	if isLiteral(s) {
		return s
	}
	return r.scrub(s)
}

var standardProperties = wordSet(`dataType value quality timestamp accessRights scanRate euType euInfo
	engineeringUnits description highEU lowEU highIR lowIR closeLabel openLabel timeZone`)

var schemaNames = wordSet(`string boolean float double decimal long int short byte unsignedLong unsignedInt
	unsignedShort unsignedByte base64Binary hexBinary dateTime time date duration QName anyType anyURI integer
	ArrayOfFloat ArrayOfInt ArrayOfUnsignedInt ArrayOfLong ArrayOfUnsignedLong ArrayOfDouble ArrayOfUnsignedShort
	ArrayOfBoolean ArrayOfString ArrayOfDateTime ArrayOfAnyType ArrayOfDecimal ArrayOfByte ArrayOfShort
	ArrayOfUnsignedByte ArrayOfDuration ArrayOfTime ArrayOfDate OPCQuality
	ReplyBase ServerStatus ReplyItemList ItemValue OPCError SubscribeReplyItemList SubscribeItemValue
	SubscribePolledRefreshReplyItemList BrowseElement ItemProperty PropertyReplyList serverState interfaceVersion
	qualityBits limitBits
	Client Server Sender Receiver MustUnderstand VersionMismatch DataEncodingUnknown noSuchProperty`)

// qname redacts a qualified name, given its prefix where n stands.
func (r *redactor) qname(n *node, s string, property bool) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return s
	}
	prefix, local := splitName(t)
	uri, declared := n.resolve(prefix)
	switch {
	case reCode.MatchString(local), schemaNames[local], property && standardProperties[local]:
	case property && r.keepPropertyNames:
		local = r.scrub(local)
	case property:
		local = r.number("VENDORPROPERTY", local)
	default:
		if head, _, ok := strings.Cut(local, "."); ok && schemaNames[head] {
			local = head + "." + "SUBCODE"
		} else {
			local = r.number("NAME", local)
		}
	}
	if prefix == "" {
		return local
	}
	if !declared {
		prefix = "undeclared"
	} else if !knownNamespace(uri) {
		prefix = r.number("vendorns", uri)
	}
	return prefix + ":" + local
}

// The element names whose content may be shown at all.
var knownElements = wordSet(`Envelope Header Body Fault faultcode faultstring faultactor detail Code Subcode
	Value Reason Text Node Role Detail NotUnderstood Upgrade SupportedEnvelope
	GetStatusResponse GetStatusResult Status StatusInfo VendorInfo SupportedLocaleIDs SupportedInterfaceVersions
	ReadResponse ReadResult RItemList Items DiagnosticInfo Quality Errors WriteResponse WriteResult
	SubscribeResponse SubscribeResult ItemValue SubscriptionPolledRefreshResponse SubscriptionPolledRefreshResult
	InvalidServerSubHandles SubscriptionCancelResponse BrowseResponse BrowseResult Elements Properties
	GetPropertiesResponse GetPropertiesResult PropertyLists
	float int unsignedInt long unsignedLong double unsignedShort boolean string dateTime anyType decimal byte short`)

// knownWords are the values that an attribute with a fixed list may have.
var knownWords = wordSet(`true false 0 1 running failed noConfig suspended test commFault good goodLocalOverride
	bad badConfigurationError badNotConnected badDeviceFailure badSensorFailure badLastKnownValue badCommFailure
	badOutOfService badWaitingForInitialData uncertain uncertainLastUsableValue uncertainSensorNotAccurate
	uncertainEUExceeded uncertainSubNormal none low high constant XML_DA_Version_1_0
	unknown readable writable readWritable noEnum analog enumerated`)

type edit struct {
	span
	with string
}

// document returns the answer as it may be saved.
func (r *redactor) document(raw string, d *document) string {
	var edits []edit
	set := func(sp span, with string) {
		if raw[sp.start:sp.end] != with {
			edits = append(edits, edit{sp, with})
		}
	}
	for _, sp := range d.opaque {
		set(sp, fmt.Sprintf("<!--[comment or instruction withheld, %d bytes]-->", sp.end-sp.start))
	}
	var walk func(n *node, inProperty bool)
	walk = func(n *node, inProperty bool) {
		if !knownElements[n.local] || !knownNamespace(n.ns) {
			set(n.outer, fmt.Sprintf("<!--[element of another namespace or name withheld, %d bytes]-->", n.outer.end-n.outer.start))
			return
		}
		inProperty = inProperty || n.local == "Properties"
		for _, a := range n.attrs {
			r.attribute(n, a, raw, set)
		}
		if len(n.kids) == 0 {
			with := r.elementText(n, inProperty)
			if with != n.text || n.hasOpaque {
				set(n.inner, escape(with))
			}
			return
		}
		for _, sp := range n.texts {
			if strings.TrimSpace(raw[sp.start:sp.end]) != "" {
				set(sp, "[text withheld]")
			}
		}
		shown := 0
		for _, k := range n.kids {
			if k.local == "Elements" {
				if shown++; shown > 5 {
					set(k.outer, "<!--[further element withheld]-->")
					continue
				}
			}
			walk(k, inProperty)
		}
	}
	walk(d.root, false)

	// Of two edits in one place the outer one counts.
	sort.SliceStable(edits, func(i, j int) bool {
		if edits[i].start != edits[j].start {
			return edits[i].start < edits[j].start
		}
		return edits[i].end > edits[j].end
	})
	var b strings.Builder
	pos := 0
	for _, e := range edits {
		if e.start < pos {
			continue
		}
		b.WriteString(raw[pos:e.start])
		b.WriteString(e.with)
		pos = e.end
	}
	b.WriteString(raw[pos:])
	return b.String()
}

func (r *redactor) attribute(n *node, a attr, raw string, set func(span, string)) {
	put := func(with string) {
		if with != a.value {
			set(a.val, escape(with))
		}
	}
	if prefix, ok := a.isNamespace(); ok {
		if !knownNamespace(a.value) {
			p := r.number("vendorns", a.value)
			set(a.val, "urn:withheld:"+p)
			if prefix != "" {
				set(a.name, "xmlns:"+p)
			}
		}
		return
	}
	if a.prefix != "" {
		switch uri, _ := n.resolve(a.prefix); {
		case !knownNamespace(uri):
			set(span{a.name.start, a.val.end + 1}, `withheld-attribute-`+fmt.Sprint(a.name.start)+`=""`)
		case a.local == "type":
			put(r.qname(n, a.value, false))
		case a.local == "nil", a.local == "mustUnderstand":
			put(r.word(a.value))
		case a.local == "lang":
			put(r.locale(a.value))
		case a.local == "encodingStyle" && knownNamespace(a.value):
		default:
			put(withheld(a.value))
		}
		return
	}
	switch a.local {
	case "RcvTime", "ReplyTime", "StartTime", "Timestamp", "RevisedSamplingRate":
		if !isLiteral(a.value) {
			put(withheld(a.value))
		}
	case "ServerState", "QualityField", "LimitField", "VendorField", "DataBufferOverflow", "MoreElements", "IsItem", "HasChildren":
		put(r.word(a.value))
	case "ClientRequestHandle", "ClientItemHandle":
		if !reOurs.MatchString(a.value) {
			put(withheld(a.value))
		}
	case "RevisedLocaleID":
		put(r.locale(a.value))
	case "ResultID", "ID", "ValueTypeQualifier":
		put(r.qname(n, a.value, false))
	case "ServerSubHandle", "SubscriptionHandle":
		put(r.name("HANDLE", a.value))
	case "ContinuationPoint":
		put(r.name("CONTINUATION", a.value))
	case "ProductVersion":
		put(emptyOr(a.value, "VERSION"))
	case "Name":
		if n.local == "Properties" {
			put(r.qname(n, a.value, true))
			return
		}
		put(r.browseName(n, "NODENAME", a.value))
	case "ItemName":
		put(r.browseName(n, "OTHERITEM", a.value))
	case "ItemPath":
		put(r.browseName(n, "OTHERPATH", a.value))
	default:
		put(withheld(a.value))
	}
}

func (r *redactor) browseName(n *node, kind, value string) string {
	if _, ours := r.known[strings.ToLower(value)]; !ours && r.keepBrowseNames && n.local == "Elements" {
		return r.scrub(value)
	}
	return r.name(kind, value)
}

func (r *redactor) word(s string) string {
	if knownWords[strings.TrimSpace(s)] || isLiteral(s) {
		return s
	}
	return withheld(s)
}

func (r *redactor) locale(s string) string {
	if reLocale.MatchString(s) {
		return s
	}
	return withheld(s)
}

func emptyOr(s, placeholder string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	return placeholder
}

// elementText redacts the text of an element without child elements.
func (r *redactor) elementText(n *node, inProperty bool) string {
	s := n.text
	parent := ""
	if n.parent != nil {
		parent = n.parent.local
	}
	switch n.local {
	case "faultcode":
		return r.qname(n, s, false)
	case "faultstring", "Text":
		return r.freeText(s)
	case "StatusInfo", "VendorInfo":
		return emptyOr(s, "VENDORSTRING")
	case "SupportedLocaleIDs":
		return r.locale(strings.TrimSpace(s))
	case "SupportedInterfaceVersions":
		return r.word(s)
	case "InvalidServerSubHandles":
		return r.name("HANDLE", s)
	case "Value":
		if parent == "Code" || parent == "Subcode" {
			return r.qname(n, s, false)
		}
	case "float", "int", "unsignedInt", "long", "unsignedLong", "double", "unsignedShort", "boolean",
		"string", "dateTime", "anyType", "decimal", "byte", "short":
	default:
		return withheld(s)
	}
	// A value.
	if t, ok := n.attr("type"); ok {
		if _, local := splitName(t); local == "QName" {
			return r.qname(n, s, false)
		}
	}
	if inProperty {
		// The text of a property can describe the plant ("Boiler 3").
		if isLiteral(s) && !r.maskValues || knownWords[s] {
			return s
		}
		return maskValue(s)
	}
	return r.value(s)
}

// otherBody redacts an answer that is not XML, such as an error page.
func (r *redactor) otherBody(body, why string) string {
	if body == "" {
		return ""
	}
	out := fmt.Sprintf("[body withheld: %s, %d bytes]", why, len(body))
	if m := regexp.MustCompile(`(?is)<title>(.{1,200}?)</title>`).FindStringSubmatch(body); m != nil {
		return out + "\n[its title: " + r.freeText(m[1]) + "]"
	}
	if len(body) <= 200 && !strings.Contains(body, "<") {
		return out + "\n[its text: " + r.freeText(body) + "]"
	}
	return out
}
