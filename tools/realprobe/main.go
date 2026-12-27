// Command realprobe asks an OPC XML-DA server the questions that the
// specification leaves open, and records how it answers. It is made to be
// run by hand against a productive server: it reads only, sends few and
// small requests one after the other, and saves its result with names and
// addresses replaced. See README.md.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	exitOK          = 0
	exitError       = 1
	exitUsage       = 2
	exitStopped     = 3 // the probe ended early; there is a result
	exitLeak        = 4 // the result still holds a name; no zip was made
	maxExtraItems   = 5
	defaultPause    = 500 * time.Millisecond
	defaultTimeout  = 15 * time.Second
	defaultRequests = 100
)

const usageIntro = `realprobe asks an OPC XML-DA server the questions that the specification leaves
open, and saves its answers with names and addresses replaced.

It READS ONLY. No option makes it write to an existing item. The only Write it
knows goes to an invented item name that cannot exist, and only with
-write-unknown-item. It uploads nothing.

Start with -dry-run, which prints every request and sends none.

The address and the names can also come from the environment: REALPROBE_URL,
REALPROBE_ITEM, REALPROBE_ITEM_PATH, REALPROBE_ANALOG_ITEM and so on. Login
data come from the environment only: REALPROBE_USER and REALPROBE_PASSWORD for
HTTP Basic, REALPROBE_HEADER ("Name: value") for one more header.

Options:
`

type extraFlag []itemRef

func (e *extraFlag) String() string { return "" }
func (e *extraFlag) Set(s string) error {
	if s == "" {
		return errors.New("empty item name")
	}
	if len(*e) == maxExtraItems {
		return fmt.Errorf("at most %d", maxExtraItems)
	}
	*e = append(*e, itemRef{Name: s})
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("realprobe", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() {
		_, _ = io.WriteString(errOut, usageIntro)
		fs.PrintDefaults()
	}
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(errOut, "realprobe: "+format+"\n", a...)
		return exitUsage
	}

	address := fs.String("url", getenv("REALPROBE_URL"), "`address` of the server, http:// or https://, without a login in it")
	type itemFlag struct {
		role       string
		name, path *string
	}
	var itemFlags []itemFlag
	for _, f := range []struct{ role, env, help string }{
		{roleItem, "REALPROBE_ITEM", "`name` of a readable item, best one that hardly ever changes"},
		{roleAnalog, "REALPROBE_ANALOG_ITEM", "`name` of a readable analog item (a changing measurement)"},
		{roleWriteOnly, "REALPROBE_WRITEONLY_ITEM", "`name` of an item known to be write-only; it is only read"},
		{roleString, "REALPROBE_STRING_ITEM", "`name` of a readable string item"},
	} {
		itemFlags = append(itemFlags, itemFlag{f.role,
			fs.String(f.role, getenv(f.env), f.help),
			fs.String(f.role+"-path", getenv(f.env+"_PATH"), "ItemPath `path` of -"+f.role+", if the server uses one")})
	}
	var extra extraFlag
	fs.Var(&extra, roleExtra, fmt.Sprintf("`name` of one more readable item, such as a date or an array, whose written form is of interest; up to %d times", maxExtraItems))

	dryRun := fs.Bool("dry-run", false, "print every request, send none")
	yes := fs.Bool("yes", false, "do not ask before starting")
	writeUnknown := fs.Bool("write-unknown-item", false, "also send three Write requests to an invented item name that cannot exist")
	pingCases := fs.Bool("ping-cases", false, "also subscribe once without a SubscriptionPingRate and once with an hour; if the cancel gets lost, the server may keep these subscriptions longer")
	skip := fs.String("skip", "", "`cases` to leave out, such as E16,D07; what depends on a Subscribe is left out with it")
	pause := fs.Duration("pause", defaultPause, "pause between two requests, 100ms to 5s")
	timeout := fs.Duration("timeout", defaultTimeout, "longest wait for an answer, 5s to 60s")
	maxRequests := fs.Int("max-requests", defaultRequests, "do not start if more requests than this are planned")
	outDir := fs.String("out", ".", "`directory` in which the result directory is made")
	maskValues := fs.Bool("mask-values", false, "hide the content of item values, keep their form (digits become 9, letters x)")
	keepBrowse := fs.Bool("keep-browse-names", false, "save the node names that Browse returns")
	keepProps := fs.Bool("keep-property-names", false, "save the names of vendor properties")
	caFile := fs.String("ca", "", "PEM `file` with the certificate authority of the server")
	insecure := fs.Bool("insecure", false, "DANGEROUS: do not check the server's certificate; whoever sits in between can read the login and forge answers")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument %q", fs.Arg(0))
	}

	// Configuration.
	u, err := url.Parse(*address)
	if err != nil {
		return fail("the address cannot be read")
	}
	switch {
	case *address == "":
		return fail("no address; use -url or REALPROBE_URL (-help shows all options)")
	case u.Scheme != "http" && u.Scheme != "https" || u.Host == "":
		return fail("the address must be http://host... or https://host...")
	case u.User != nil:
		return fail("no login in the address, please; use REALPROBE_USER and REALPROBE_PASSWORD")
	case *pause < 100*time.Millisecond || *pause > 5*time.Second:
		return fail("-pause must be between 100ms and 5s")
	case *timeout < 5*time.Second || *timeout > time.Minute:
		return fail("-timeout must be between 5s and 60s")
	}
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	cfg := config{url: u, pause: *pause, timeout: *timeout, maxRequests: *maxRequests, extra: extra,
		user: getenv("REALPROBE_USER"), password: getenv("REALPROBE_PASSWORD"),
		allowed: map[string]bool{"write-unknown-item": *writeUnknown, "ping-cases": *pingCases},
		skip:    map[string]bool{}, items: map[string]itemRef{}, log: say}
	if h := getenv("REALPROBE_HEADER"); h != "" {
		name, value, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(name) == "" || strings.ContainsAny(h, "\r\n") {
			return fail(`REALPROBE_HEADER must be "Name: value"`)
		}
		cfg.headerName, cfg.header = strings.TrimSpace(name), strings.TrimSpace(value)
	}
	supplied := map[string]bool{}
	for _, f := range itemFlags {
		if *f.name != "" {
			cfg.items[f.role] = itemRef{*f.name, *f.path}
		} else if *f.path != "" {
			return fail("-%s-path without -%s", f.role, f.role)
		}
		supplied[f.role] = *f.name != ""
		supplied[f.role+"-path"] = *f.path != ""
	}
	exists := map[string]bool{}
	for _, k := range allCases() {
		exists[k.id] = true
	}
	for _, id := range strings.FieldsFunc(strings.ToUpper(*skip), func(c rune) bool { return c == ',' || c == ' ' }) {
		if !exists[id] {
			return fail("-skip: there is no case %s", id)
		}
		if id == "A01" {
			return fail("-skip: A01 shows whether the address is right and cannot be left out")
		}
		cfg.skip[id] = true
	}
	if u.Scheme == "https" {
		cfg.tls = &tls.Config{MinVersion: tls.VersionTLS10} // Old servers know nothing newer.
		if *caFile != "" {
			pem, err := os.ReadFile(*caFile)
			if err != nil {
				return fail("-ca: %v", err)
			}
			cfg.tls.RootCAs = x509.NewCertPool()
			if !cfg.tls.RootCAs.AppendCertsFromPEM(pem) {
				return fail("-ca: no certificate in the file")
			}
		}
		if *insecure {
			cfg.tls.InsecureSkipVerify = true
			say("!!! -insecure: THE SERVER'S CERTIFICATE IS NOT CHECKED. Whoever sits between this machine and the")
			say("!!! server can read the login and forge the answers. Prefer -ca with the server's authority.")
		}
	}
	if u.Scheme == "http" && (cfg.user != "" || cfg.header != "") {
		say("Note: over http:// the login data travel unencrypted.")
	}

	e := newEngine(cfg)
	e.red.maskValues, e.red.keepBrowseNames, e.red.keepPropertyNames = *maskValues, *keepBrowse, *keepProps
	plan := e.plan()
	if *dryRun {
		printPlan(say, e, plan)
		return exitOK
	}
	if len(plan) > *maxRequests {
		return fail("%d requests are planned, more than -max-requests %d", len(plan), *maxRequests)
	}

	say("Server:   %s", u)
	say("Requests: at most %d, one at a time, %s apart, plus one clean-up request if a cancel fails", len(plan), *pause)
	say("Duration: about %s if the server answers quickly", (time.Duration(len(plan)) * (*pause + 100*time.Millisecond)).Round(time.Second))
	if *writeUnknown {
		say("Write:    three requests to the invented item %q; no existing item is written", e.real.invented)
	} else {
		say("Write:    none, the probe only reads")
	}
	if !*yes {
		_, _ = io.WriteString(out, "Start? Type yes: ")
		line, _ := bufio.NewReader(in).ReadString('\n')
		if strings.TrimSpace(strings.ToLower(line)) != "yes" {
			say("Nothing was sent.")
			return exitError
		}
	}

	// The directory is made first: it would be a pity to fail at that after
	// the server has been asked.
	started := time.Now()
	dir := filepath.Join(*outDir, "realprobe-result-"+started.UTC().Format("20060102T150405Z"))
	if err := os.Mkdir(dir, 0o700); err != nil {
		_, _ = fmt.Fprintf(errOut, "realprobe: %v\n", err)
		return exitError
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	finished := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			stop() // A second Ctrl-C ends the program at once.
			_, _ = fmt.Fprintln(errOut, "\nStopping. An open subscription is cancelled first; a second Ctrl-C prevents that.")
		case <-finished:
		}
	}()
	e.run(ctx, plan)
	close(finished)

	rep := &report{engine: e, started: started, planned: len(plan), insecure: *insecure, flags: map[string]any{
		"supplied": supplied, "extraItems": len(extra), "skip": sortedKeys(cfg.skip),
		"writeUnknownItem": *writeUnknown, "pingCases": *pingCases, "maskValues": *maskValues,
		"keepBrowseNames": *keepBrowse, "keepPropertyNames": *keepProps, "insecure": *insecure,
		"ownCA": *caFile != "", "basicAuth": cfg.user != "", "customHeader": cfg.headerName != "",
		"pauseMs": pause.Milliseconds(), "timeoutMs": timeout.Milliseconds(),
	}}
	if err := rep.write(dir); err != nil {
		_, _ = fmt.Fprintf(errOut, "realprobe: %v\n", err)
		return exitError
	}
	say("\n%d requests sent in %s. Result: %s", e.sent, time.Since(started).Round(time.Second), dir)
	if e.stopped != "" {
		say("The probe stopped early: %s", e.stopped)
	}
	found, unsure, err := rep.leaks(dir)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "realprobe: %v\n", err)
		return exitError
	}
	if len(unsure) > 0 {
		say("CHECK BY HAND: %s cannot be searched for, because the probe's own texts contain the same word.", strings.Join(unsure, ", "))
	}
	if len(found) > 0 {
		say("!!! NOT CLEAN. These placeholders' real names are still in the result; no zip was made:")
		for _, f := range found {
			say("!!!   %s", f)
		}
		return exitLeak
	}
	zipped, err := pack(dir)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "realprobe: %v\n", err)
		return exitError
	}
	say("No supplied name, address or login was found in the files. Still read them before you pass them on.")
	say("To hand back: %s", zipped)
	if e.stopped != "" {
		return exitStopped
	}
	return exitOK
}

// printPlan shows the requests as they would be sent, with the real names.
func printPlan(say func(string, ...any), e *engine, plan []kase) {
	v := e.real
	v.serverNow = time.Now()
	v.serverNowSure = true
	v.handle = "HANDLE-FROM-THE-SUBSCRIBE-BEFORE"
	v.continuation = "CONTINUATIONPOINT-FROM-F01"
	say("Dry run: nothing is sent. This print holds the real names and the address; do not pass it on.")
	say("Handles and ContinuationPoints come from earlier answers; times follow the server's clock.\n")
	for i, k := range plan {
		ct, action := k.headers()
		say("===== %d/%d  %s  %s", i+1, len(plan), k.id, k.question)
		say("POST %s\nContent-Type: %s", e.cfg.url, ct)
		if action != "" {
			say("SOAPAction: %s", action)
		}
		if e.cfg.user != "" {
			say("Authorization: Basic [set, not shown]")
		}
		if e.cfg.headerName != "" {
			say("%s: [set, not shown]", e.cfg.headerName)
		}
		say("\n%s", k.request(v))
	}
	for _, k := range allCases() {
		if o, ok := e.results[k.id]; ok {
			say("not run: %s  %s  (%s)", k.id, k.question, o.reason)
		}
	}
	say("\n%d requests would be sent, plus one clean-up request if a cancel fails.", len(plan))
}
