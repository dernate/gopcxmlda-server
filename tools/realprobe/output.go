package main

import (
	"archive/zip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"time"
)

const probeVersion = "1"

// report is what the result directory is written from.
type report struct {
	engine   *engine
	started  time.Time
	planned  int
	flags    map[string]any
	insecure bool
}

func (r *report) ordered() []*outcome {
	var out []*outcome
	for _, k := range allCases() {
		if o, ok := r.engine.results[k.id]; ok {
			out = append(out, o)
		}
	}
	return append(out, r.engine.cleanups...)
}

// The program's own source, to tell which one made a result: a commit is not
// known under "go run", and in a git worktree Go names the wrong one.
//
//go:embed *.go go.mod
var source embed.FS

func sourceID() string {
	h := sha256.New()
	names, _ := source.ReadDir(".") // sorted; an embedded file can be read
	for _, n := range names {
		b, _ := source.ReadFile(n.Name())
		// Git may have changed the line ends on Windows.
		_, _ = fmt.Fprintf(h, "%s\n%s\n", n.Name(), strings.ReplaceAll(string(b), "\r\n", "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func commit() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		rev, dirty := "", ""
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				rev = s.Value
			}
			if s.Key == "vcs.modified" && s.Value == "true" {
				dirty = " with local changes"
			}
		}
		if rev != "" {
			return rev + dirty
		}
	}
	return "unknown (run with go run?)"
}

// safeAnswer returns the redacted body and the facts read from it.
func (r *report) safeAnswer(o *outcome) (string, facts) {
	red := r.engine.red
	if o.doc == nil {
		if o.raw == "" {
			return "", facts{soap: "none"}
		}
		why := "not well-formed XML, or none"
		f := facts{soap: "none"}
		f.add("body is no XML document")
		return red.otherBody(o.raw, why), f
	}
	body := red.document(o.raw, o.doc)
	d, err := parseXML(body)
	if err != nil {
		// Cannot be shown to be clean, so it is not saved.
		return "[body withheld: the probe could not redact it]", facts{soap: "none"}
	}
	return body, extract(d)
}

// headerLines returns the answer's headers that say something about the
// protocol, and of the telling ones only that they were there.
func (r *report) headerLines(o *outcome) []string {
	var out []string
	show := func(name string) {
		if v := o.header.Get(name); v != "" {
			out = append(out, name+": "+r.engine.red.freeText(v))
		}
	}
	show("Content-Type")
	if o.length >= 0 {
		out = append(out, fmt.Sprintf("Content-Length: %d", o.length))
	}
	if o.chunked {
		out = append(out, "Transfer-Encoding: chunked")
	}
	if v := o.header.Get("Allow"); v != "" {
		show("Allow")
	}
	for _, v := range o.header.Values("WWW-Authenticate") {
		scheme, _, _ := strings.Cut(v, " ")
		out = append(out, "WWW-Authenticate: "+r.engine.red.freeText(scheme)+" [rest withheld]")
	}
	for _, name := range []string{"Server", "X-Powered-By", "X-AspNet-Version", "Set-Cookie", "Location"} {
		state := "absent"
		if len(o.header.Values(name)) > 0 {
			state = "present [withheld]"
		} else if name != "Server" {
			continue
		}
		out = append(out, name+": "+state)
	}
	return out
}

func (r *report) write(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, "cases"), 0o700); err != nil {
		return err
	}
	save := func(name, content string) error {
		return os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(content), 0o600)
	}
	// Whatever repository this directory may lie in, git ignores it.
	if err := save(".gitignore", "*\n"); err != nil {
		return err
	}
	e := r.engine
	var rows strings.Builder
	cases := []map[string]any{}
	ran := 0
	for _, o := range r.ordered() {
		entry := map[string]any{"id": o.id, "ran": o.ran}
		cases = append(cases, entry)
		question := o.question
		if o.informs != "" {
			question += " (" + o.informs + ")"
		}
		if !o.ran {
			entry["reason"] = o.reason
			fmt.Fprintf(&rows, "| %s | %s | - | - | not run | %s |\n", o.id, cell(question), cell(o.reason))
			continue
		}
		ran++
		entry["order"] = o.seq
		entry["startedAfterMs"] = o.start.Sub(r.started).Milliseconds()
		entry["tookMs"] = o.took.Milliseconds()

		entry["contentType"] = o.contentType
		entry["soapAction"] = o.action
		if err := save("cases/"+o.id+".request.xml", o.request); err != nil {
			return err
		}
		body, f := r.safeAnswer(o)
		var resp strings.Builder
		status := "-"
		if o.status != 0 {
			status = fmt.Sprint(o.status)
			fmt.Fprintf(&resp, "%s %d %s\n%s\n\n%s", o.proto, o.status, http.StatusText(o.status),
				strings.Join(r.headerLines(o), "\n"), body)
		}
		if o.failure != "" {
			fmt.Fprintf(&resp, "\n[no complete answer: %s]\n", o.failure)
			f.codes = append(f.codes, "no complete answer: "+o.failure)
			entry["failure"] = o.failure
		}
		if o.parseErr != nil && f.soap == "none" {
			fmt.Fprintf(&resp, "\n[not readable as XML at %s]\n", o.parseErr)
		}
		if o.truncated {
			f.add("answer longer than %d bytes, reading stopped", maxBody)
		}
		if o.charset != "" && o.charset != "utf-8" {
			f.add("charset %s, saved as UTF-8", r.engine.red.freeText(o.charset))
		}
		if err := save("cases/"+o.id+".response.txt", resp.String()); err != nil {
			return err
		}
		if ct := o.header.Get("Content-Type"); ct != "" {
			f.add("Content-Type %s", e.red.freeText(ct))
		}
		entry["status"] = o.status
		fmt.Fprintf(&rows, "| %s | %s | %s | %s | %s | %s |\n", o.id, cell(question), status, f.soap,
			cell(strings.Join(f.codes, "; ")), cell(strings.Join(f.list, "; ")))
	}

	var s strings.Builder
	s.WriteString("# Result of realprobe\n\n")
	s.WriteString("Names, addresses and vendor strings are replaced by placeholders. Read all files before you pass them on.\n\n")
	fmt.Fprintf(&s, "- probe version %s, source %s, commit %s\n- started %s\n- requests sent: %d, clean-up included; planned at most %d\n- cases that ran: %d of %d\n",
		probeVersion, sourceID(), commit(), r.started.UTC().Format(time.RFC3339), e.sent, r.planned, ran, len(cases))
	if e.stopped != "" {
		fmt.Fprintf(&s, "- **The probe stopped early:** %s\n", cell(e.stopped))
	}
	if e.real.serverNowSure {
		fmt.Fprintf(&s, "- the server's clock minus the probe's: %+.1f s\n", e.clockOffset.Seconds())
	}
	if r.insecure {
		s.WriteString("- **-insecure was used: the server's certificate was not checked**\n")
	}
	s.WriteString("\nPage numbers are those of the OPC XML-DA 1.0 specification. The order in which the cases ran is in run.json.\n\n")
	s.WriteString("| Case | Question | HTTP | SOAP | Fault and ResultIDs | Facts |\n|---|---|---|---|---|---|\n")
	s.WriteString(rows.String())
	if err := save("summary.md", s.String()); err != nil {
		return err
	}

	run, err := json.MarshalIndent(map[string]any{
		"probeVersion": probeVersion,
		"source":       sourceID(),
		"commit":       commit(),
		"startedUTC":   r.started.UTC().Format(time.RFC3339),
		"url":          e.cfg.url.Scheme + "://HOST/[withheld]",
		"options":      r.flags,
		"planned":      r.planned,
		"requestsSent": e.sent,
		"stopped":      e.stopped,
		"cases":        cases,
	}, "", "  ")
	if err != nil {
		return err
	}
	return save("run.json", string(run)+"\n")
}

func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ", "\r", " ", "<", "&lt;").Replace(s)
}

// files lists the result's files, relative and with slashes.
func files(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) == ".zip" || d.Name() == ".gitignore" {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		out = append(out, filepath.ToSlash(rel))
		return err
	})
	sort.Strings(out)
	return out, err
}

// leaks searches the finished files for everything that must not be in
// them. A name that the probe's own fixed texts contain cannot be judged;
// it is returned as unsure.
func (r *report) leaks(dir string) (found, unsure []string, err error) {
	var fixed strings.Builder
	for _, k := range allCases() {
		fixed.WriteString(k.question + "\n" + k.informs + "\n" + k.request(r.engine.safe) + "\n")
		ct, action := k.headers()
		fixed.WriteString(ct + "\n" + action + "\n")
	}
	for _, m := range []map[string]bool{knownElements, knownWords, schemaNames, standardProperties, genericWords} {
		fixed.WriteString(strings.Join(sortedKeys(m), "\n") + "\n")
	}
	var check []secret
	for _, s := range r.engine.red.secrets {
		if s.soft {
			continue
		}
		if len(s.find(fixed.String())) > 0 {
			unsure = append(unsure, s.placeholder)
			continue
		}
		check = append(check, s)
	}
	names, err := files(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return nil, nil, err
		}
		plain := string(b)
		for _, text := range []string{plain, unescape(plain)} {
			for _, s := range check {
				if len(s.find(text)) > 0 {
					found = append(found, s.placeholder+" in "+name)
				}
			}
		}
	}
	return found, unsure, nil
}

// pack writes the zip into the directory itself, where .gitignore covers it.
func pack(dir string) (path string, err error) {
	names, err := files(dir)
	if err != nil {
		return "", err
	}
	base := filepath.Base(dir)
	path = filepath.Join(dir, base+".zip")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	z := zip.NewWriter(f)
	for _, name := range names {
		w, err := z.Create(base + "/" + name)
		if err != nil {
			return "", err
		}
		in, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return "", err
		}
		_, err = io.Copy(w, in)
		_ = in.Close()
		if err != nil {
			return "", err
		}
	}
	return path, z.Close()
}
