package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dernate/gopcxmlda-server/internal/capture"
)

const (
	soap11 = "SOAP 1.1"
	soap12 = "SOAP 1.2"
)

// envelopes has the SOAP versions by their namespace.
var envelopes = map[string]string{
	"http://schemas.xmlsoap.org/soap/envelope/": soap11,
	"http://www.w3.org/2003/05/soap-envelope":   soap12,
}

// schemas are the entry points: each imports opcxmlda.xsd.
var schemas = map[string]string{
	soap11: "testdata/schema/soap11-envelope.xsd",
	soap12: "testdata/schema/soap12-strict.xsd",
}

// mediaTypes are what each version's HTTP binding asks for.
var mediaTypes = map[string]string{
	soap11: "text/xml",
	soap12: "application/soap+xml",
}

// document is a file with a SOAP envelope.
type document struct {
	path string
	soap string // soap11 or soap12
	kind string // local name of the Body's first child, or "(empty Body)"
}

// classify finds out what is in the file, leaving its validity to xmllint.
func classify(path string) (document, error) {
	doc := document{path: path, kind: "(empty Body)"}
	f, err := os.Open(path)
	if err != nil {
		return doc, err
	}
	defer func() { _ = f.Close() }()
	d := xml.NewDecoder(bufio.NewReader(f))
	depth, inBody := 0, false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) && doc.soap != "" {
			return doc, nil
		}
		if err != nil {
			return doc, fmt.Errorf("not a SOAP envelope: %w", err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			depth++
			switch {
			case depth == 1:
				doc.soap = envelopes[tok.Name.Space]
				if tok.Name.Local != "Envelope" || doc.soap == "" {
					return doc, fmt.Errorf("not a SOAP envelope: the root element is {%s}%s", tok.Name.Space, tok.Name.Local)
				}
			case depth == 2:
				inBody = tok.Name.Local == "Body"
			case depth == 3 && inBody:
				doc.kind = tok.Name.Local
				return doc, nil
			}
		case xml.EndElement:
			depth--
		}
	}
}

// wrongContent returns what is wrong with a reply whose Body has an element of
// this kind, or "". The schema cannot tell: it declares the requests, too, and
// leaves open whether there is anything in the Body.
func wrongContent(kind string) string {
	if slices.Contains(append(replies(), "Fault"), kind) {
		return ""
	}
	return "the content of the Body is neither the response of an operation nor a Fault"
}

// batch is how many documents one xmllint process gets.
const batch = 200

// validate returns what xmllint has against each of the documents, by path,
// and "" for a valid one.
func validate(ctx context.Context, docs []document) (map[string]string, error) {
	verdicts := map[string]string{}
	for _, version := range slices.Sorted(maps.Keys(schemas)) {
		var paths []string
		for _, doc := range docs {
			if doc.soap == version {
				paths = append(paths, doc.path)
			}
		}
		for chunk := range slices.Chunk(paths, batch) {
			// --huge: some tests are about responses of many megabytes.
			args := append([]string{"--nonet", "--huge", "--noout", "--schema", schemas[version]}, chunk...)
			var stderr bytes.Buffer
			cmd := exec.CommandContext(ctx, "xmllint", args...)
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				return nil, err
			}
			refused, verdictErr := readVerdicts(stderr.String(), chunk, verdicts)
			if verdictErr != nil {
				return nil, fmt.Errorf("%w (xmllint: %v)", verdictErr, cmd.ProcessState)
			}
			if (refused > 0) != (err != nil) {
				return nil, fmt.Errorf("xmllint refused %d documents, which does not agree with its exit code (%v):\n%s",
					refused, cmd.ProcessState, clip(stderr.String()))
			}
		}
	}
	return verdicts, nil
}

// readVerdicts takes xmllint's messages about paths apart and returns how
// many of them it refused. Every document must have a verdict of its own:
// silence is not a sign of validity. Nor is "validates" if there is another
// message, as with a namespace name that is not a URI, which the schema has
// no say in.
func readVerdicts(output string, paths []string, verdicts map[string]string) (refused int, err error) {
	valid := map[string]bool{}
	messages := map[string][]string{}
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\n")
		if p, ok := strings.CutSuffix(line, " validates"); ok && slices.Contains(paths, p) {
			valid[p] = true
			continue
		}
		if p, _, ok := strings.Cut(line, ":"); ok && slices.Contains(paths, p) {
			messages[p] = append(messages[p], line[len(p)+1:])
		}
	}
	for _, p := range paths {
		if !valid[p] {
			refused++
			if len(messages[p]) == 0 {
				return refused, fmt.Errorf("no verdict about %s in the output of xmllint:\n%s", p, clip(output))
			}
		}
		verdicts[p] = strings.Join(messages[p], "\n")
	}
	return refused, nil
}

// count is about the responses of one kind.
type count struct{ responses, distinct, valid int }

// failure is an invalid body and who got it.
type failure struct {
	records []capture.Record
	kind    string
	message string
}

type report struct {
	dir       string
	responses int
	distinct  int
	validated int
	soap      map[string]*count // by SOAP version and kind
	other     map[string]*count // what is no SOAP, by status and media type
	cutOff    []capture.Record
	invalid   []failure
	expected  int // invalid ones that the known findings cover
}

// check validates what was recorded in dir. Responses that l covers are not
// among the report's invalid ones.
func check(ctx context.Context, dir string, l *ledger) (*report, error) {
	records, err := capture.ReadIndex(dir)
	if err != nil {
		return nil, err
	}
	rep := &report{dir: dir, responses: len(records), soap: map[string]*count{}, other: map[string]*count{}}
	// The same bytes with another media type are another response.
	byBody := map[string][]capture.Record{}
	for _, r := range records {
		if isSOAP(r.ContentType) && r.SendError != "" && r.Size < r.ContentLength {
			// The connection broke, after which there is no point in
			// going on. The rest is not an XML document.
			rep.cutOff = append(rep.cutOff, r)
			continue
		}
		key := r.Body + " " + r.ContentType
		if !isSOAP(r.ContentType) {
			key += fmt.Sprint(" ", r.Status)
		}
		byBody[key] = append(byBody[key], r)
	}
	rep.distinct = len(byBody)

	var docs []document
	recordsOf := map[string][]capture.Record{}
	variants := map[string]int{} // media types with which a document was sent
	for _, key := range slices.Sorted(maps.Keys(byBody)) {
		rs := byBody[key]
		r := rs[0]
		fail := func(kind, message string) {
			rep.invalid = append(rep.invalid, failure{records: rs, kind: kind, message: message})
		}
		if !isSOAP(r.ContentType) {
			kind := otherKind(r)
			add(rep.other, kind, len(rs))
			problem, err := unexpected(dir, kind, rs)
			if err != nil {
				return nil, err
			}
			if problem != "" {
				fail(kind, problem)
			}
			continue
		}
		if r.Body == "" {
			fail("no body", "a response of type "+r.ContentType+" without a body")
			continue
		}
		doc, err := classify(filepath.Join(dir, r.Body))
		if err != nil {
			fail("not a SOAP envelope", err.Error())
			continue
		}
		add(rep.soap, doc.soap+" "+doc.kind, len(rs))
		if mt, _, _ := mime.ParseMediaType(r.ContentType); mt != mediaTypes[doc.soap] {
			fail(doc.soap+" "+doc.kind, "a "+doc.soap+" envelope sent as "+r.ContentType)
			continue
		}
		if problem := wrongContent(doc.kind); problem != "" {
			fail(doc.soap+" "+doc.kind, problem)
			continue
		}
		// The same envelope can have been sent with two spellings of the media
		// type. That is one document and one failure, of all who got it.
		if recordsOf[doc.path] == nil {
			docs = append(docs, doc)
		}
		recordsOf[doc.path] = append(recordsOf[doc.path], rs...)
		variants[doc.path]++
	}
	verdicts, err := validate(ctx, docs)
	if err != nil {
		return nil, err
	}
	for _, doc := range docs {
		rep.validated++
		if msg := verdicts[doc.path]; msg != "" {
			f := failure{records: recordsOf[doc.path], kind: doc.soap + " " + doc.kind, message: msg}
			if l.covers(f) {
				rep.expected++
			} else {
				rep.invalid = append(rep.invalid, f)
			}
			continue
		}
		rep.soap[doc.soap+" "+doc.kind].valid += variants[doc.path]
	}
	return rep, nil
}

func add(m map[string]*count, kind string, responses int) {
	if m[kind] == nil {
		m[kind] = &count{}
	}
	m[kind].responses += responses
	m[kind].distinct++
}

// isSOAP reports whether a body of this type claims to be a SOAP envelope.
func isSOAP(contentType string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	return strings.HasSuffix(mt, "xml")
}

func otherKind(r capture.Record) string {
	if r.Body == "" {
		return fmt.Sprintf("%d without a body (%s request)", r.Status, r.Method)
	}
	mt, _, _ := mime.ParseMediaType(r.ContentType)
	if mt == "" {
		mt = "no media type"
	}
	return fmt.Sprintf("%d %s", r.Status, mt)
}

// notSOAP are the kinds of responses that need not be SOAP, and whether that
// can be the answer to a POST, by which SOAP requests come. A new kind has to
// be entered here, so that no reply gets out of the validation unnoticed by
// having the wrong media type, or none.
var notSOAP = map[string]struct{ toPOST bool }{
	"200 application/json":                 {}, // the health check, as is 503
	"200 without a body (HEAD request)":    {},
	"503 application/json":                 {},
	"204 without a body (OPTIONS request)": {},             // CORS preflight
	"403 text/plain":                       {toPOST: true}, // from another site
	"405 text/plain":                       {toPOST: true}, // also by the health check
	"408 text/plain":                       {toPOST: true},
	"415 text/plain":                       {toPOST: true},
}

// unexpected returns what is wrong with a response of this kind, which is not
// said to be SOAP, or "".
func unexpected(dir, kind string, rs []capture.Record) (string, error) {
	expected, ok := notSOAP[kind]
	if !ok {
		return "not a SOAP response, nor of another expected kind (notSOAP)", nil
	}
	for _, r := range rs {
		if r.Method == http.MethodPost && !expected.toPOST {
			return "not a SOAP response, but the answer to a POST", nil
		}
	}
	if rs[0].Body == "" {
		return "", nil
	}
	body, err := os.ReadFile(filepath.Join(dir, rs[0].Body))
	if err != nil {
		return "", err
	}
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")) {
		return "an XML document sent as " + rs[0].ContentType, nil
	}
	return "", nil
}

// examples is how many bytes of a request and a response are printed.
const examples = 3000

func (r *report) print(out io.Writer) {
	fmt.Fprintf(out, "   %d responses, %d of them different, %d validated, %d invalid and %d more due to known findings\n",
		r.responses, r.distinct, r.validated, len(r.invalid), r.expected)
	fmt.Fprintf(out, "   %-46s %9s %9s %9s\n", "SOAP, by version and content", "responses", "different", "valid")
	for _, k := range slices.Sorted(maps.Keys(r.soap)) {
		c := r.soap[k]
		fmt.Fprintf(out, "   %-46s %9d %9d %9d\n", k, c.responses, c.distinct, c.valid)
	}
	fmt.Fprintf(out, "   not SOAP, of an expected kind unless listed as invalid:\n")
	for _, k := range slices.Sorted(maps.Keys(r.other)) {
		c := r.other[k]
		fmt.Fprintf(out, "   %-46s %9d %9d\n", k, c.responses, c.distinct)
	}
	fmt.Fprintf(out, "   %-46s %9d\n", "SOAP, but the connection broke while sending", len(r.cutOff))
	for _, t := range tests(r.cutOff) {
		fmt.Fprintf(out, "     %s\n", t)
	}
	r.printInvalid(out)
}

// position is what differs in the same message about different documents.
var position = regexp.MustCompile(`(?m)^\d+: `)

// printInvalid prints the invalid responses with the same message together.
func (r *report) printInvalid(out io.Writer) {
	groups := map[string][]failure{}
	for _, f := range r.invalid {
		key := f.kind + "\n" + position.ReplaceAllString(f.message, "")
		groups[key] = append(groups[key], f)
	}
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		fs := groups[key]
		kind, message, _ := strings.Cut(key, "\n")
		fmt.Fprintf(out, "\nINVALID: %s, %d different responses\n%s\n", kind, len(fs), indent(clip(message)))
		var all []capture.Record
		for _, f := range fs {
			all = append(all, f.records...)
		}
		fmt.Fprintf(out, "  got by\n%s\n", indent(strings.Join(tests(all), "\n")))
		first := fs[0].records[0]
		fmt.Fprintf(out, "  one request (%s)\n%s\n", first.Test, indent(r.content(first.Request)))
		fmt.Fprintf(out, "  and its response\n%s\n", indent(r.content(first.Body)))
	}
}

func (r *report) content(name string) string {
	if name == "" {
		return "(none)"
	}
	data, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		return err.Error()
	}
	return clip(string(data))
}

func clip(s string) string {
	if len(s) > examples {
		return strings.ToValidUTF8(s[:examples], "") + fmt.Sprintf("... (%d bytes)", len(s))
	}
	return s
}

func indent(s string) string { return "    " + strings.ReplaceAll(s, "\n", "\n    ") }

// tests returns the names of the tests that got rs.
func tests(rs []capture.Record) []string {
	names := map[string]bool{}
	for _, r := range rs {
		names[r.Test] = true
	}
	return slices.Sorted(maps.Keys(names))
}
