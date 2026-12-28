# Package Structure

```
gopcxmlda-server/
  xmlda/                   OPC XML-DA 1.0 vocabulary: values, qualities, result codes, names. No XML.
  backend/                 Small composable backend interfaces + domain types.
  clock/                   Clock/Timer abstraction + real implementation.
  clock/clocktest/         Fake clock for deterministic tests.
  telemetry/               Logger/Metrics interfaces + no-op defaults.
  server/                  http.Handler + Server wrapper, Config, Deps, orchestration.
  internal/wire/           The 8 operations' requests and responses + dispatch.
  internal/soap/           SOAP 1.1/1.2 envelope + fault. No OPC vocabulary.
  internal/subscription/   Subscription Manager (storage, scheduling, Hold+Wait, reaper).
  internal/quality/        Which qualities go without a value, for server and subscription.
  internal/lexical/        Literals of the types of XML Schema, for xmlda and wire.
  internal/valuecheck/     What server, wire and subscription may do with an xmlda.Value and an application may not.
  internal/layout/         Test of which package may import which.
  examples/basic-server/   In-memory reference backend + runnable example.
  test/consumer/           Module of a user: shows that the public packages are enough.
  testdata/                Real and synthetic SOAP fixtures (requests/, responses/, faults/, invalid/, golden/).
```

Dependency graph (no cycles):

```
xmlda ←── backend ←── internal/subscription ←── server
xmlda ←── internal/wire ←── server ──→ internal/soap
clock, telemetry ←── internal/subscription, server
```

`internal/layout` has the complete list, as a test.

## Why this split and no finer

ADR-012 has the reasons for what is public and what is internal, and supersedes what this section says about
`xmlda` as one package with the operations.

**`soap` vs. `xmlda` as two packages, not one.** SOAP envelope/fault handling (SOAP 1.1 vs. 1.2 shapes, plus
tolerant parsing of the two non-conformant legacy fault shapes actually observed in `testdata/faults/`) is
substantial, self-contained complexity with nothing to do with OPC semantics — it deserves its own tests
independent of any OPC-XML-DA round-trip test, and is genuinely reusable if this codebase or another ever
needs another document/literal SOAP protocol. `soap` never imports `xmlda`; `server` instantiates
`soap.Envelope[T]` generically for each of its 8 operations, avoiding boilerplate duplication without
coupling the dependency the wrong way.

**`Value`/`OPCQuality`/`ErrorCode` stay inside `xmlda`, not a separate "vocabulary" package.** These types
have no independent existence outside an OPC XML-DA message — a `Value` outside that context means nothing.
Splitting them out would buy no real isolation (Go does not penalize a package for importing symbols it
doesn't use, so `backend` importing all of `xmlda` for these three types costs nothing at compile time or
at the API-stability level that actually matters: `Value`/`OPCQuality`/`ErrorCode` are stable regardless of
future churn in the operation-request/response structs) and would only add `xmlda.opcvalue.Value{...}`
stutter and import-graph noise. This was one explicit point of disagreement between the two original design
passes — the backend-focused pass initially wanted a hard split purely for import-direction hygiene — and
the resolution favors the mega-prompt's own instruction to avoid artificially fine-grained package structure
over a split that defends against a risk (accidental instability propagation) Go's own compiler behavior
doesn't actually create.

**`backend` has no HTTP/XML/SOAP awareness.** It depends only on `xmlda`'s vocabulary types and the standard
library. This is the one split that *is* worth enforcing: a third-party server implementation's backend code
should never need to know about `net/http`, `encoding/xml`, or SOAP envelopes — only about items, values,
quality, and OPC result codes.

**`subscription` has no HTTP/SOAP awareness either.** It is independently unit-testable and reusable if this
engine were ever fronted by a non-HTTP transport (not a near-term goal, but a natural consequence of the
split, not something built for its own sake).

**`clock`/`clock/clocktest` are split from each other** so production code can never accidentally import
test-only helpers — a real risk if the fake clock lived in the same package as `clock.Real`.

**`telemetry` is its own leaf package**, not folded into `server`, specifically to avoid an import cycle:
both `server` and `subscription` need to log/emit metrics, so the interfaces must live somewhere both can
depend on without either depending on the other.

**No umbrella package.** `server.New`/`server.NewServer` already are the library's single entry point; a
further wrapping package would be indirection without benefit.

## Package-by-package file layout (initial; grows as needed, not upfront)

```
xmlda/
  value.go          Value, ScalarType, Kind, Array, RawValue, Decimal, constructors, accessors
  convert.go        Value.ConvertTo
  encodable.go      Value.CheckEncodable
  checked.go        what other packages of the module may do with a Value (internal/valuecheck)
  quality.go        OPCQuality, QualityField, LimitField
  errors.go         ErrorCode, standard code vars
  qname.go          QName, namespaces
  property.go       PropertyID constants, StandardPropertyName
  browsefilter.go, serverstate.go

internal/wire/
  namespace.go      Document, Decode, resolveQName, decoderScopes
  valuecodec.go     ValueElement: an xmlda.Value as an element
  qualitycodec.go   QualityElement
  rawvalue.go, literals.go, charset.go, clienttext.go
  opcerrors.go      OPCError, Errors, DedupeErrors
  replybase.go      ReplyBase
  requestoptions.go RequestOptions
  itemparams.go     ItemParams, MergeItemParams
  itemvalue.go, itemproperty.go
  getstatus.go, read.go, write.go, subscribe.go, subscriptionpolledrefresh.go,
  subscriptioncancel.go, browse.go, getproperties.go
  dispatch.go       Operation registry, IdentifyOperation

internal/soap/
  envelope.go       Envelope[T], Header, Body[T], package-local QName
  fault.go          Fault, tolerant UnmarshalXML for all 4 observed shapes, consistent MarshalXML
                    (no separate action.go: SOAPAction is trivial string concatenation, built where
                    server/dispatch needs it in WP-5/WP-9 rather than given its own file)

backend/
  backend.go        StatusProvider, Reader, Writer, Browser, PropertyReader, ChangeNotifier,
                     Backend, domain types (ItemRef, ItemSample, Result[T], Error)

clock/
  clock.go          Clock, Timer, Real
clock/clocktest/
  clocktest.go      Fake

telemetry/
  telemetry.go      Logger, Metrics, no-op defaults

internal/subscription/
  manager.go        Manager, subState, storage, shutdown sequencing
  poll.go           poll-mode scheduling
  push.go           push-mode (ChangeNotifier) draining
  refresh.go        SubscriptionPolledRefresh Hold+Wait blocking
  reaper.go         abandonment sweep

server/
  server.go         Server (net/http wrapper), Start/Shutdown
  handler.go        Handler (http.Handler), dispatch/orchestration
  config.go         Config, defaults
  deps.go           Deps
  requiresfault.go  DefaultRequiresFault

examples/basic-server/
  main.go
  memorybackend/     in-memory Backend implementation, including ChangeNotifier (push mode)
```
