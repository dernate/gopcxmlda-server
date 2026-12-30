# Package Structure

The library is the module `github.com/dernate/gopcxmlda-server`. It needs Go 1.26 or newer and the standard
library only. [ADR-012](decisions/012-public-packages.md) has the reasons for what is public and what is
internal.

## Public packages

| Package | What it is for |
|---|---|
| `server` | The HTTP handler and server, their configuration and dependencies. |
| `backend` | The contract a data source implements. |
| `backend/backendtest` | Conformance tests for a backend. |
| `xmlda` | The vocabulary: values, qualities, result codes, names. No XML. |
| `clock` | The time source `server.Deps` takes, and the real one. |
| `clock/clocktest` | A fake clock for tests. |
| `telemetry` | The `Logger` and `Metrics` interfaces, and no-op implementations. |
| `examples/basic-server` | A runnable server (a program). |
| `examples/basic-server/memorybackend` | The in-memory backend of that program. |

[public-api.md](public-api.md) describes the exported names.

## Internal packages

Go's rule for `internal` goes by import path: only code under `github.com/dernate/gopcxmlda-server/` may
import these. That includes the modules `test/clientintegration` and `test/dockerintegration`, whose paths
begin with it, and both have tests that do. This is why `test/consumer` has a path of its own,
`example.com/consumer`: there the compiler refuses such an import, as in the module of a user.

| Package | What it is for |
|---|---|
| `internal/wire` | The requests and responses of the 8 operations, operation dispatch, namespaces and character sets, and how values and qualities are read and written. |
| `internal/soap` | SOAP 1.1 and 1.2 envelope and fault. No OPC vocabulary. |
| `internal/subscription` | The subscription engine: see [subscription-model.md](subscription-model.md). |
| `internal/element` | Which XML elements belong to a protocol. |
| `internal/lexical` | Literals of the types of XML Schema: dates, times, numbers. |
| `internal/quality` | Which qualities go without a value. |
| `internal/valuecheck` | What `server`, `internal/wire` and `internal/subscription` may do with an `xmlda.Value` and an application may not. |
| `internal/repeated` | Keeps a condition that repeats from flooding the log. |
| `internal/backendslots` | Bounds the calls inside a backend (`Config.MaxConcurrentBackendCalls`). |
| `internal/capture` | Records responses in tests, for the schema check (build tag `gopcxmlda_capture`). |
| `internal/schemacheck` | A program that validates the responses of the tests against the schemas. |
| `internal/logtest` | A helper for tests that look at what is logged. |
| `internal/layout` | Tests only: the rules below. |

## Other modules

Each has a `go.mod` of its own and is not part of `go test ./...` in the root.

| Module directory | Packages | What it is for |
|---|---|---|
| `test/consumer` (module `example.com/consumer`) | the root package (a program and its tests) | Builds a server with the public packages alone, as a user does. |
| `test/clientintegration` | the root package (tests only) | Drives the server with the client library `github.com/dernate/gopcxmlda`. |
| `test/dockerintegration` | the root package (tests), `server`, `plantbackend` | Runs the server and foreign clients in containers. |

## Who may import whom

`internal/layout/layout_test.go` lists, for the non-test code of a package (with any build constraint), the
packages of this repository it may import. It covers every package outside `test/`, where a package that is
not in the list fails the test, and the packages under `test/` that are in the list:
`test/dockerintegration/server` and `plantbackend`. It does not look at the other packages under `test/`, and
not at test files.

| Package | May import |
|---|---|
| `clock`, `telemetry`, `internal/capture`, `internal/element`, `internal/layout`, `internal/lexical`, `internal/logtest`, `internal/repeated`, `internal/soap`, `internal/valuecheck`, `internal/backendslots` | nothing of this repository |
| `xmlda` | `internal/lexical`, `internal/valuecheck` |
| `backend` | `xmlda` |
| `backend/backendtest` | `backend`, `xmlda` |
| `clock/clocktest` | `clock` |
| `internal/quality` | `xmlda` |
| `internal/schemacheck` | `internal/capture` |
| `internal/wire` | `xmlda`, `internal/element`, `internal/lexical`, `internal/valuecheck` |
| `internal/subscription` | `backend`, `clock`, `telemetry`, `xmlda`, `internal/backendslots`, `internal/quality`, `internal/repeated`, `internal/valuecheck` |
| `server` | `backend`, `clock`, `telemetry`, `xmlda`, `internal/backendslots`, `internal/capture`, `internal/element`, `internal/quality`, `internal/repeated`, `internal/soap`, `internal/subscription`, `internal/valuecheck`, `internal/wire` |
| `examples/basic-server` | `backend`, `server`, `telemetry`, `xmlda`, its `memorybackend` |
| `examples/basic-server/memorybackend` | `backend`, `server`, `telemetry`, `xmlda` |
| `test/dockerintegration/plantbackend` | `backend`, `server`, `telemetry`, `xmlda` |
| `test/dockerintegration/server` | the same and `plantbackend` |

The tests of the same package add these rules:

- `xmlda`, `backend` and `backend/backendtest` do not import `encoding/xml`. `xmlda` does not depend on it
  indirectly either; that is checked in the present build configuration and in as many others as it takes to
  include every file.
- No exported declaration of a public package has a type of an internal package. The declarations that
  mention `any` are on a list.
- No public way makes a value of a vendor's type: only `xmlda.Value.Raw` mentions `xmlda.RawValue`, every
  exported declaration that mentions `Value` or `Array` is on a list, and `Value` and `Array` have no
  exported fields and no methods with a pointer receiver.
- The functions of `internal/valuecheck` that reach into a `Value` have a list of the packages that use them.

## Files

```
server/                  handler.go (request path, faults), server.go (Server), config.go, deps.go,
                         getstatus.go read.go write.go readback.go browse.go continuation.go
                         getproperties.go subscribe.go refresh.go cancel.go,
                         itemvalue.go replyvalues.go coerce.go opcontext.go (locale) deadline.go
                         limits.go budget.go errors.go texts.go origin.go health.go requiresfault.go
                         repeatedlog.go capture_on.go capture_off.go
internal/wire/           one file per operation, dispatch.go doc.go namespace.go charset.go contenttype.go root.go,
                         valuecodec.go derivedtype.go literals.go rawvalue.go qualitycodec.go,
                         itemvalue.go itemparams.go itemproperty.go requestoptions.go replybase.go
                         opcerrors.go clienttext.go
internal/soap/           envelope.go fault.go
internal/backendslots/   backendslots.go
internal/subscription/   manager.go create.go poll.go suspects.go calls.go push.go order.go refresh.go
                         reduce.go reaper.go
xmlda/                   value.go checked.go encodable.go convert.go quality.go errors.go qname.go
                         property.go browsefilter.go serverstate.go doc.go
backend/                 backend.go
backend/backendtest/     backendtest.go rules.go qualifiers.go restore.go order.go guard.go
testdata/                requests/ responses/ faults/ golden/ schema/ literals.json
```
