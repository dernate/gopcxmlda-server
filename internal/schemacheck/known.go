package main

import (
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// finding is a known reason for which xmllint objects to a response that the
// server is to send nevertheless. It covers a response only if each of
// xmllint's messages about it matches one and all tests that got it are listed.
// What it covers is printed with every run, and the run fails if a listed test
// does not get such a response any more: then the entry has to go.
//
// A defect of the server stays a failure. It is only listed, as such, once it
// has been decided to fix it later.
type finding struct {
	name    string
	defect  bool // or else the specification permits the response
	reason  string
	message *regexp.Regexp
	tests   []string // without the path of the module
}

// known are the findings, the more specific ones first.
var known = []finding{
	{
		// The tests write or return values of a made-up vendor's type. The
		// namespaces in the pattern are theirs, so that an undefined type in
		// that of OPC XML-DA or XML Schema is not covered. Nor is a type on any
		// other element than those that have a value.
		name: "vendor type",
		reason: "\"Servers may support values of a type other than those specified above\" (§2.7.1, p.24). " +
			"A value of a vendor's type is passed on as it is, and only the vendor's schema could say whether it is valid.",
		message: regexp.MustCompile(`: Element '\{http://opcfoundation\.org/webservices/XMLDA/1\.0/\}(Value|anyType)', attribute '\{http://www\.w3\.org/2001/XMLSchema-instance\}type': The QName value '\{(urn:(v|own|vendor)|n+)\}[A-Za-z]+' of the xsi:type attribute does not resolve to a type definition\.$`),
		tests: []string{
			"server.TestReqType_ItemsOwnType",
			"server.TestTypesOfValues",
			"server.TestUndefinedTypeOfTheProtocol",
			"server.TestVendorValue_CannotBreakOtherClientsResponses",
			"server.TestVendorValue_ChangeOfNamespaceIsReported",
			"server.TestVendorValue_ChangingWhatRawReturnsChangesNoReply",
			"server.TestVendorValue_NamespacesCountAgainstTheResponseLimit",
			"server.TestWrite_ValueTypeNamespacesAreIdentifiers",
		},
	},
	{
		// The test measures the work for years of 65536 digits, and a refresh has as
		// many of them as fit. xmllint cuts its message off before it says more.
		name: "year of many digits",
		reason: "A gYear may have more than four digits (XML Schema Part 2, 3.2.11), without a limit. " +
			"xmllint supports only a few.",
		message: regexp.MustCompile(`: Element '\{http://opcfoundation\.org/webservices/XMLDA/1\.0/\}Value': '9{1000}9+$`),
		tests:   []string{"server.TestValueCost_PolledRefresh"},
	},
	{
		// KNOWN DEFECT, to be fixed, see hardening list. The test has a backend
		// that puts "bad\x01" in every text. The schema does not object to the
		// reply; xmllint's parser does.
		name:   "altered namespace name",
		defect: true,
		reason: "A backend gives a result code or property a namespace with a character XML does not allow. " +
			"The server replaces it by U+FFFD, as in every text, and logs that as an error (logAlteredText). " +
			"The reply is well-formed and valid by the schema, but the name is not a URI, which the backend's was not either.",
		message: regexp.MustCompile(`^\d+: namespace error : xmlns:ext\d*: '(urn:)?bad\x{FFFD}' is not a valid URI$`),
		tests:   []string{"server.TestAlteredTexts_EveryBackendString"},
	},
}

// ledger collects which responses the known findings cover.
type ledger struct {
	findings []finding
	covered  map[string][]failure // by the finding's name
}

func newLedger(findings []finding) *ledger {
	return &ledger{findings: findings, covered: map[string][]failure{}}
}

// covers reports whether f is due to known findings only, and notes it.
func (l *ledger) covers(f failure) bool {
	names := map[string]bool{}
	for line := range strings.SplitSeq(f.message, "\n") {
		i := slices.IndexFunc(l.findings, func(k finding) bool { return k.message.MatchString(line) })
		if i < 0 {
			return false
		}
		for _, t := range tests(f.records) {
			if !slices.Contains(l.findings[i].tests, shortName(t)) {
				return false
			}
		}
		names[l.findings[i].name] = true
	}
	for name := range names {
		l.covered[name] = append(l.covered[name], f)
	}
	return true
}

// unused returns what is listed and did not occur.
func (l *ledger) unused() []string {
	var out []string
	for _, k := range l.findings {
		seen := map[string]bool{}
		for _, f := range l.covered[k.name] {
			for _, t := range tests(f.records) {
				seen[shortName(t)] = true
			}
		}
		for _, t := range k.tests {
			if !seen[t] {
				out = append(out, k.name+": "+t)
			}
		}
	}
	return out
}

func (l *ledger) print(out io.Writer) {
	fmt.Fprintf(out, "\n== responses xmllint objects to for a known reason (internal/schemacheck/known.go)\n")
	l.printKind(out, "permitted by the specification", false)
	l.printKind(out, "KNOWN DEFECT, to be fixed, see hardening list", true)
}

// printKind prints the findings that are defects, or those that are not.
func (l *ledger) printKind(out io.Writer, title string, defect bool) {
	total := 0
	var list strings.Builder
	for _, k := range l.findings {
		if k.defect != defect {
			continue
		}
		total += len(l.covered[k.name])
		kinds := map[string]int{}
		for _, f := range l.covered[k.name] {
			kinds[f.kind]++
		}
		fmt.Fprintf(&list, "  %s, %d different responses\n    %s\n", k.name, len(l.covered[k.name]), k.reason)
		for _, kind := range slices.Sorted(maps.Keys(kinds)) {
			fmt.Fprintf(&list, "    %4d %s\n", kinds[kind], kind)
		}
		fmt.Fprintf(&list, "%s\n", indent(strings.Join(k.tests, "\n")))
	}
	fmt.Fprintf(out, "%s: %d different responses\n%s", title, total, list.String())
}

// shortName is a test's name without its package's path.
func shortName(test string) string { return test[strings.LastIndexByte(test, '/')+1:] }
