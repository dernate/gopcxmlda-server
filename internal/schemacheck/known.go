package main

import (
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// finding is a known reason for invalid responses that is still open. It
// covers a response only if each of xmllint's messages about it matches one
// and all tests that got it are listed. What it covers is printed with every
// run, and the run fails if a listed test does not get such a response any
// more: then the entry has to go.
type finding struct {
	name    string
	reason  string
	message *regexp.Regexp
	tests   []string // without the path of the module
}

// known are the open findings, the more specific ones first.
var known = []finding{
	{
		name: "nil value",
		reason: "The text of the specification asks for a Value of type xsi:nil (§3.3.2 p.49, §3.4.1 p.52, §3.5.2 p.60), " +
			"but its schema does not declare Value nillable (Appendix B, p.86). The library follows the text; see xmlda.NewNil.",
		message: regexp.MustCompile(`\}Value': (The element is not 'nillable'\.|'' is not a valid value of the atomic type 'xs:(int|double)'\.)$`),
		tests: []string{
			"server.TestEveryResultIDHasItsErrorsEntry",
			"server.TestHandleSubscribe_ImpossibleReqTypeRejectsTheItem",
			"server.TestHandleSubscribe_UntypedNilDoesNotDecideReqType",
			"server.TestHandleWrite_ReadBackIsReportedAsRead",
			"server.testWriteOnlyItem",
		},
	},
	{
		name: "undefined type in the OPC namespace",
		reason: "A client writes a value whose xsi:type names a type that the specification's namespace does not have. " +
			"The server hands it to the backend like a vendor's type, and returns it when it is read.",
		message: regexp.MustCompile(`type': The QName value '\{http://opcfoundation\.org/webservices/XMLDA/1\.0/\}t' of the xsi:type attribute does not resolve to a type definition\.$`),
		tests:   []string{"server.TestWrite_ValueTypeNamespacesAreIdentifiers"},
	},
	{
		name: "vendor type",
		reason: "A value of a type from a vendor's namespace, which the library passes on as it is. " +
			"Only the vendor's schema, which there is none of here, could make it valid.",
		message: regexp.MustCompile(`type': The QName value '\{(urn:v|n+)\}[Ttn]+' of the xsi:type attribute does not resolve to a type definition\.$`),
		tests: []string{
			"server.TestReqType_ItemsOwnType",
			"server.TestVendorValue_CannotBreakOtherClientsResponses",
			"server.TestVendorValue_ChangeOfNamespaceIsReported",
			"server.TestVendorValue_NamespacesCountAgainstTheResponseLimit",
			"server.TestWrite_ValueTypeNamespacesAreIdentifiers",
		},
	},
	{
		name: "altered namespace name",
		reason: "A backend gives a result code or property a namespace with a character XML does not allow. " +
			"The server replaces it by U+FFFD, which makes the reply well-formed, but the name is not a URI.",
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
	fmt.Fprintf(out, "\n== invalid responses due to known, open findings (internal/schemacheck/known.go)\n")
	for _, k := range l.findings {
		kinds := map[string]int{}
		for _, f := range l.covered[k.name] {
			kinds[f.kind]++
		}
		fmt.Fprintf(out, "KNOWN: %s, %d different responses\n    %s\n", k.name, len(l.covered[k.name]), k.reason)
		for _, kind := range slices.Sorted(maps.Keys(kinds)) {
			fmt.Fprintf(out, "    %4d %s\n", kinds[kind], kind)
		}
		fmt.Fprintf(out, "%s\n", indent(strings.Join(k.tests, "\n")))
	}
}

// shortName is a test's name without its package's path.
func shortName(test string) string { return test[strings.LastIndexByte(test, '/')+1:] }
