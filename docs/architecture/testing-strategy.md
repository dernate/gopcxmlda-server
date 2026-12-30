# Testing Strategy

## Commands

In the repository root:

```sh
go test ./...
go test -race ./...
go vet ./...
go run ./internal/schemacheck        # needs xmllint
(cd test/clientintegration && go test ./...)
(cd test/consumer && go test ./...)
(cd test/dockerintegration && go test -timeout 70m ./...)   # needs Docker; the command of CI
```

`go test ./...` in the root does not reach the three modules under `test/`, which have their own `go.mod`.

`go test -race ./...` takes several minutes, most of them in `server`. The default limit of `go test` is 10
minutes for each package; a slower machine needs a higher `-timeout`.

## Kinds of tests

**Unit and handler tests** are next to the code. The tests of `server` drive a `Handler` over `httptest` or a
`Server` on a listener, with backends written for the case. `examples/basic-server/memorybackend` is tested
like a backend of a user, with the conformance kit.

**Virtual time.** Two tools:

- `clock/clocktest.Fake`, passed as `server.Deps.Clock` or to the subscription engine: `Advance` fires what is
  due, `WaitForPending` waits until a timer is armed.
- `testing/synctest`, where a bound is on real time (timeouts of backend calls, poll slots, connection
  deadlines). Tests of the engine and of `server` pass a `bubbleClock` in such a bubble, which is the real
  clock except that no timer is due at once: a timer of zero delay lasts 1 ns. This works around a bug of
  Go 1.26 (seen with go1.26.12), where such timers in a bubble share a race-detector context and `go test
  -race` crashes now and then (`internal/subscription/testutil_test.go`, `server/testutil_test.go`).

**Race detector.** `go test -race ./...` is part of CI. It needs cgo and a C compiler.

**Golden files.** `testdata/golden` has one response per operation, a second one for `Read`, and a fault, byte for byte except for what varies, written by
`TestGoldenResponses` (`server/wireformat_test.go`). A difference means that the wire format changed. To
rewrite them after an intended change:

```sh
go test ./server -run TestGoldenResponses -update-golden
```

The same file checks the responses to the same requests for duplicate attributes, namespaces, the order of the elements within an item
value and `xsi:type` values without an external parser, because `encoding/xml` accepts what strict parsers refuse.

**Fixtures.** `testdata/requests`, `testdata/responses` and `testdata/faults` hold request, response and fault
documents, some captured from real systems with names replaced. `testdata/literals.json` lists literals of the
XML Schema types with whether they are valid.

**Schema check of every reply.** `go run ./internal/schemacheck` runs the tests of the root module and of
`test/clientintegration` with the build tag `gopcxmlda_capture`, which makes `server` record every response in
the directory named by `GOPCXMLDA_CAPTURE_DIR`, and validates each with `xmllint` against `testdata/schema`,
for SOAP 1.1 and 1.2. It also checks that `xmllint` refuses what it should (`testdata/schema/selftest`).
`-dir <directory>`, empty or not yet existing, keeps the recorded documents. Accepted findings are listed with their reason in
`internal/schemacheck/known.go`. See [ADR-019](decisions/019-schema-validation.md).

**Fuzz targets.** `go test ./...` runs their seed inputs.

| Package | Targets |
|---|---|
| `internal/wire` | `FuzzRequest`, `FuzzCharset`, `FuzzValueCodec`, `FuzzRawValue`, `FuzzQualityCodec`, `FuzzQNameScope`, `FuzzResolveQName` |
| `internal/soap` | `FuzzEnvelope` |
| `internal/lexical` | `FuzzScanners` |
| `xmlda` | `FuzzConvertLiteral` |
| `server` | `FuzzServeHTTP` |

`scripts/fuzz.sh [duration [package...]]` fuzzes every fuzz target of the root module, one after the other, or
those of the packages named:

```sh
scripts/fuzz.sh                # every target, for the shortest duration allowed
scripts/fuzz.sh 5m ./server    # the targets of one package, 5 minutes each
```

The duration is given in hours, minutes and seconds, and is at least three times the time after which Go takes
an input for a hang: 30 s with Go 1.26, where that is 10 s, and 180 s with Go 1.27, where it is 60 s.
`GOTOOLCHAIN=go1.26.<patch>` gives the shorter one.

CI fuzzes every target for 35 s on each push and pull request to `main` and `dev1`, with Go 1.26: with 1.27 an
input that hangs would not be reported within 35 s and the job would pass.

A failing input in a red `fuzz` job is a real bug, also if the push did not bring it in; the job is red as
well if it ran out of time, a target did not get past its seeds or a package did not compile. The log prints
the failing input, and the job uploads it. Commit it as a seed under `testdata/fuzz/<Target>/` in the package
of the target, together with the fix; `go test -run '<Target>/<file>' <package>` reproduces it (for a hang add
`-timeout 60s`).

This is a smoke test, not a long fuzzing campaign: each target gets a short run from the committed seeds, and
a hang that is first met in the last 10 s of a target is missed.

**Conformance kit.** `backend/backendtest` is a public test suite for backends. Its own tests run it against
backends that break one rule each and expect the check to fail, and against conforming ones.

**Layout guard.** `internal/layout` checks which package imports which and what the public API mentions
([package-structure.md](package-structure.md)). It needs the source tree. `test/consumer` shows with the
compiler that the public packages are enough to build a server; its `main.go` is a minimal one.

**A client library.** `test/clientintegration` drives the server in process with
`github.com/dernate/gopcxmlda` v1.4.0, and with raw requests. That library has the same author as the server,
so this shows that the two agree.

**Containers.** `test/dockerintegration` needs Docker; a rootless one can be named with
`DOCKER_HOST=unix:///run/user/<uid>/docker.sock`. The tests fail, not skip, without a daemon. They need
network access to build images.

- The server in a container, driven by `gopcxmlda`: every operation, tolerated input, continuation points,
  default limits.
- A soak test under load, `DOCKERINTEGRATION_SOAK` long (default 30 s); `-short` skips it.
- Three foreign clients, each in a container, each making an exact number of checks. A run with another
  number fails.

  | Client | What it is | Checks |
  |---|---|---|
  | `pyopcxmlda` 0.1.3 | An OPC XML-DA client in Python | 78 |
  | `haskell` | The client [olafklinke/opc-xml-da-client](https://github.com/olafklinke/opc-xml-da-client) at commit `8a49b61` | 160 |
  | `zeep` 4.3.1 | A generic SOAP stack built from `testdata/schema/opcxmlda.wsdl` | 57 |

  `DOCKERINTEGRATION_CLIENTS` selects some of them. The Haskell image compiles a GHC snapshot, which takes
  long when the image is not cached. No .NET client is tested. See [interoperability.md](../interoperability.md).

## CI

`.github/workflows/ci.yml` runs on pushes and pull requests to `main` and `dev1`, with the newest patch
release of each Go line.

| Job | Go | What it runs |
|---|---|---|
| `build-and-test` | 1.26.x, 1.27.x | `go build`, `go vet`, `go test`, `go test -race` in the root |
| `schema-validate` | 1.26.x | The golden files, regenerated, through `xmllint`; then `internal/schemacheck` |
| `client-integration-test` | 1.26.x, 1.27.x | `test/clientintegration` |
| `consumer-test` | 1.26.x | `go mod tidy -diff`, `go vet`, `go test` in `test/consumer` |
| `docker-integration-test` | 1.26.x, 1.27.x | `test/dockerintegration`; the step is limited to 75 minutes (`-timeout 70m`); `DOCKERINTEGRATION_GO_VERSION` sets the Go version of the server image |
| `govulncheck` | 1.26.x, 1.27.x | `govulncheck` v1.11.0 in the root, `test/clientintegration` and `test/dockerintegration` |
| `lint` | 1.26.x | `go mod tidy -diff` and `golangci-lint` v2.13.2 on the same three modules (`.golangci.yml`) |

The workflow sets no other time limit.
