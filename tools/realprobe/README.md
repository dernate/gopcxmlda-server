# realprobe

realprobe asks an OPC XML-DA 1.0 server the questions that the specification
leaves open or answers twice, and records how a real server answers. You run it
by hand against your server, read the result, and pass it on if you are content
with it.

It is a program of its own. It uses nothing but the Go standard library and none
of this repository's packages, and it sends fixed XML texts, so that you see
what is on the wire.

## What it does to your server

- **It only reads.** No option makes it write to an existing item. The only
  Write that it knows goes to an item name which it invents at every start
  (`realprobe-no-such-item-` and 32 random characters), and only if you give
  `-write-unknown-item`. Even then the Write is left out unless a Read has shown
  first that your server refuses that name.
- **It is gentle.** One request at a time, half a second apart, each with one or
  a few items: about 75 requests, and none is repeated. It says how many it
  plans and waits for your `yes`. Every request has a time limit of 15 seconds.
- **It cleans up.** It makes about ten subscriptions, one after the other, each
  with one or two items, and cancels each before the next. If you press Ctrl-C
  or an error ends the run, it cancels the open one first. Should the cancel not
  arrive, the server is asked to drop the subscription after 20 seconds of
  silence (SubscriptionPingRate).
- **It stops on trouble**: after two connection errors or two 5xx answers without
  a SOAP body in a row, at once if the login is refused (so that no account gets
  locked), and at once if the first answer is not SOAP (wrong address).

A few requests are wrong on purpose: an unknown operation, an empty Body, one
text that is not well-formed, an unknown header, invented handles and item
names. They are there to see the error answers, and may leave entries in your
server's log. Case E16 asks for a sampling rate of 1 ms for one item and cancels
about half a second later; leave it out with `-skip E16` if you do not want that.

## Build

You need Go 1.21 or newer. In this directory:

    go run . -help

If the machine that reaches the server has no Go, build elsewhere and copy the
one file over:

    GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o realprobe.exe .
    GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -o realprobe .

In PowerShell set the variables first: `$env:GOOS="windows"; $env:GOARCH="amd64"; go build -o realprobe.exe .`

## Run

**1. Supply the address and some items.** All are optional except the address; a
case whose item is missing is reported as "not run: needs ...", never guessed.
The more you supply, the more questions get an answer.

| Option | Environment | Which item |
|---|---|---|
| `-url` | `REALPROBE_URL` | address of the server, `http://` or `https://` |
| `-item` | `REALPROBE_ITEM` | a readable item that hardly ever changes, such as a setpoint |
| `-analog-item` | `REALPROBE_ANALOG_ITEM` | a measurement that changes often |
| `-writeonly-item` | `REALPROBE_WRITEONLY_ITEM` | an item that can only be written; it is only read here |
| `-string-item` | `REALPROBE_STRING_ITEM` | a text |
| `-extra-item` | - | one more item whose written form is of interest, such as a date, a time or an array; up to 5 times |

If your server uses an ItemPath, each of the first four has a partner, such as
`-item-path` or `REALPROBE_ITEM_PATH`.

A login comes from the environment only, so that it does not end up in the shell
history: `REALPROBE_USER` and `REALPROBE_PASSWORD` for HTTP Basic,
`REALPROBE_HEADER` (`Name: value`) for one header of your own.

Linux:

    export REALPROBE_URL='http://server/path'
    export REALPROBE_ITEM='...' REALPROBE_ANALOG_ITEM='...'

Windows PowerShell:

    $env:REALPROBE_URL='http://server/path'
    $env:REALPROBE_ITEM='...'; $env:REALPROBE_ANALOG_ITEM='...'

**2. Look at what would be sent.** This sends nothing and does not connect. The
print holds the real names; keep it to yourself.

    go run . -dry-run

**3. Run it.** It takes about a minute.

    go run .

**4. Optionally** run it again with the Write to the invented item:

    go run . -write-unknown-item

Further options:

| Option | Meaning |
|---|---|
| `-yes` | do not ask before starting |
| `-skip E16,D07` | leave out cases; what depends on a Subscribe goes with it |
| `-ping-cases` | also subscribe once without a SubscriptionPingRate and once with an hour. Off by default: if such a cancel gets lost, the server may keep the subscription for an hour or as long as it likes |
| `-pause`, `-timeout`, `-max-requests` | 500ms, 15s, 100 |
| `-out` | where the result directory is made |
| `-mask-values` | hide the content of item values and keep their form |
| `-keep-browse-names`, `-keep-property-names` | save the names that Browse returns, or those of vendor properties |
| `-ca file.pem` | certificate authority of the server |
| `-insecure` | do not check the server's certificate. Dangerous: whoever sits in between can read the login. Prefer `-ca` |

The probe goes to the server directly; it uses no proxy, not even one set in the
environment, and follows no redirect.

Exit codes: 0 done, 1 error or no `yes`, 2 wrong options, 3 stopped early (there
is a result), 4 a name was found in the result (no zip was made).

## The result

`realprobe-result-<UTC time>/` holds

- `summary.md`: one line per case,
- `cases/<id>.request.xml` and `cases/<id>.response.txt`,
- `run.json`: version (with a fingerprint of the source), options, order and duration of the cases,
- a zip of all this, the one file to hand back.

Nothing is uploaded. The case numbers never change their meaning, so results of
different servers can be compared.

### Replaced by placeholders

- the address: host name, IP addresses, port, path, also inside error texts
- the item names and paths that you supplied: `ITEM1`, `PATH1`, ...
- all other item names; the node names that Browse returns; of more than five
  nodes the rest is left out
- login data. Request headers with login data are not saved at all
- `ProductVersion`, `VendorInfo` and `StatusInfo`; words of `VendorInfo` in error
  texts too
- names and namespaces of vendor properties, and the text of property values
- subscription handles and ContinuationPoints
- `DiagnosticInfo`, the `detail` of a fault, comments, unknown elements and
  attributes, and pages that are not XML: only their length is kept, and the
  title or a short text of such a page
- the headers `Server`, `X-Powered-By`, `X-AspNet-Version`, `Set-Cookie` and
  `Location`: only whether they were there

### Not replaced

- **the values of your items**, unless you use `-mask-values`: `12.5E+01` then
  becomes `99.9E+99`, a letter becomes `x`. `true` and `false` are hidden as such.
  Numbers in the properties of an item (such as its range) are treated alike
- timestamps, the server's start time, supported languages, sampling rates
- the first line of error texts, up to 300 characters. Names that the probe
  knows are replaced in it, and so is what looks like an address, a file path or
  a dotted name. **A name that only you would recognise can remain**

### Before you hand it back

1. The probe searches its own files for everything you supplied. If it finds
   something it says `NOT CLEAN` and makes no zip. If it says `CHECK BY HAND`,
   a name is so ordinary a word that it could not search for it.
2. Read `summary.md`, above all the column with the facts: texts in quotation
   marks and values.
3. Look through `cases/*.response.txt` for names of plants, people, companies.
4. If something is wrong, do not hand it back. Tell what kind of thing it was.

**Never commit a result.** This repository is public. `.gitignore` here and
inside every result directory keeps git from picking it up; do not override it.

## Tests

    go test ./...

They run against a server inside the test. They prove, among other things, that
the names, addresses, login data and vendor strings appear in no file of the
result, that `-dry-run` connects to nobody, and that an interrupted run cancels
its subscription.
