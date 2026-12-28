# Backend Implementation

Your backend is a plain Go value — no interface it implements ever needs to know about HTTP, SOAP, or XML
encoding. Package `backend` defines the contract; this document describes what each part must guarantee
beyond what the Go doc comments already say. Read `backend/backend.go`'s doc comments alongside this — they
are kept in sync.

## The `backend.Backend` struct

```go
type Backend struct {
	Status     StatusProvider // required
	Reader     Reader         // required; MAY additionally implement ChangeNotifier
	Writer     Writer         // optional; nil ⇒ every Write item → E_ACCESS_DENIED
	Browser    Browser        // optional; nil ⇒ Browse faults E_NOTSUPPORTED
	Properties PropertyReader // optional; nil ⇒ GetProperties faults E_NOTSUPPORTED
}
```

`Backend.Validate()` (called by `server.New`) only checks `Status` and `Reader` are non-nil. A nil
`Writer`/`Browser`/`Properties` is a normal, well-defined feature-detection signal, not a misconfiguration —
you don't need a stub implementation just to leave a capability unsupported.

## `StatusProvider` — required

```go
GetStatus(ctx context.Context, locale string) (ServerStatus, error)
```

`ServerStatus.State` is consulted by the server layer **on every request**, not just `GetStatus` — before
any other backend call is made, the server checks `server.DefaultRequiresFault(operation, state)` and faults with
`E_SERVERSTATE` if the current state forbids that operation. `StartTime` must stay constant across the
server process's lifetime (a client may poll it to detect a restart). `SupportedLocaleIDs` must list at
least one entry.

## Checking your backend: `backendtest`

Everything on this page is a contract, and until now every part of it was
prose. `backend/backendtest` turns the checkable parts into a test suite
you run from your own package:

```go
func TestConformance(t *testing.T) {
	backendtest.Run(t, func(t *testing.T) backendtest.Fixture {
		be := newMyBackend(t)
		return backendtest.Fixture{
			Backend:      be.AsBackend(),
			ReadableItem: backend.ItemRef{ItemName: "Plant.Line1.Temp"},
			UnknownItem:  backend.ItemRef{ItemName: "no.such.item"},
			WritableItem: backend.ItemRef{ItemName: "Plant.Line1.Setpoint"},
			WriteValue:   xmlda.NewFloat64(42),
		}
	})
}
```

It checks result length and order, that an unknown item is a per-item
`ResultID` rather than a whole-operation error, that every returned
`Value` can actually be encoded, that a continuation cursor is treated as
untrusted input, that `WatchItems` closes its channel when its context is
done, and more. Anything the fixture does not describe is skipped, so a
backend implementing only `Status` and `Reader` is a supported shape.
`examples/basic-server/memorybackend` runs the suite as a worked example.

## The context you are given

Every method receives a `context.Context`, and it is the request's — so
values an HTTP middleware placed in it (an authenticated principal, a
tenant, a trace) reach you. A subscription's polls and its `WatchItems`
call carry the values of the `Subscribe` request that created it, but
none of its cancellation or deadline: a subscription outlives the call
that created it, and its lifetime is the manager's to end.

**Honor cancellation.** The server bounds every backend call itself
(`Config.BackendTimeout`), so a blocking call no longer wedges it — but
the goroutine, and whatever it holds, stays alive with nobody waiting for
the result. A backend that checks `ctx.Done()` releases its connection or
transaction when the client has already gone.

**Do not end the goroutine you are called on.** `runtime.Goexit`, which `testing.T.Fatal` uses, counts as a
panic: the call has no result, and the client gets a fault.

**Do not block indefinitely without checking `ctx`.** In poll mode this is
sharper than it looks: `Config.MaxConcurrentPolls` (32 by default) bounds
how many poll calls run at once across *all* subscriptions, so 32 stuck
reads stop the refresh of every subscription on the server.

## Who may change what

**Do not change what you have returned or sent.** That goes for the elements of every slice (`[]Result[…]`,
`BrowseResult.Elements`, `[]Property`, `SupportedLocaleIDs`, the rates of `ReviseSamplingRates`) and for what
their pointers point to (`WriteOutcome.Value`/`Quality`/`Timestamp`, `BrowseElement.Ref`, `Property.Ref`). The
server does not copy all of it and reads it after your method has returned. A mutex of yours does not help,
since you have released it by then: this is a data race, and it can mix up values or end the process.

```go
// Wrong: the next Read, on another goroutine, overwrites what the server is still reading.
b.results = b.results[:0]
// Right: a new slice for each call.
results := make([]backend.Result[backend.ItemSample], len(items))
```

You need not copy anything that never changes. The server does not modify what it gets, so a fixed list of
properties, locales or elements can be returned every time. An `xmlda.Value` cannot be changed and can be shared
freely; its constructors copy the slices they are given, so a receive buffer is yours again as soon as
`xmlda.NewFloat64Array(buf)` has returned.

**What you are given is yours.** The slices of a request, and what their pointers point to, are made for this
call. The server neither changes them nor reads their elements again, so you may keep and modify them, also after
the call has been given up because of its timeout.

## `Reader` — required

```go
Read(ctx context.Context, items []ReadRequestItem) ([]Result[ItemSample], error)
```

- The returned slice must have **exactly one `Result` per requested item, in the same order** — the server
  does not reorder or re-pair them.
- A non-nil `error` return is interpreted as a **whole-operation** failure (a SOAP Fault) — use it only for
  infrastructure problems (backend unreachable, context deadline exceeded), never for a single bad item.
- Per-item conditions (unknown item, access denied, out of range, ...) go in that item's own
  `Result.ResultID` — see [Error mapping](#error-mapping-mechanism) below.
- `Reader` is also called by the subscription engine: once at `Subscribe` time (to validate items and seed
  initial values) and, for poll-mode subscriptions, on every sampling tick.
- `Value.IsNil()` (not the Go zero value) is how you signal "Bad quality, no last-known value at all" as
  opposed to a stale-but-present value — set `Value` to `xmlda.NewNil(declaredType)` for the former.

### `ChangeNotifier` — optional enhancement of `Reader`

```go
WatchItems(ctx context.Context, items []WatchRequest) (<-chan ChangeEvent, error)
```

Detected via a type assertion (`reader.(backend.ChangeNotifier)`), the same idiom as `http.Flusher` off
`http.ResponseWriter` — not a separate `Backend` field. If your `Reader` implements this, the subscription
engine pushes changes through it instead of polling `Read` on a schedule. Implement it only if your data
source can genuinely notify on change; a `Reader` without it is polled at
`ItemParams.RequestedSamplingRate` (or `Config.DefaultSamplingRate` if the client requested "fastest
practical"). See `examples/basic-server/memorybackend/backend.go` for a complete implementation (one drain
goroutine per subscription, and one cleanup goroutine per `WatchItems` call — both bounded by `ctx` with no
other exit path, which is the pattern to follow for your own implementation: **never start a goroutine here
without a documented, ctx-bound way for it to stop**).

## `Writer` — optional

```go
Write(ctx context.Context, items []WriteRequestItem) ([]Result[WriteOutcome], error)
```

If `WriteRequestItem.Quality` and/or `.Timestamp` are non-nil, you **must apply Value+Quality+Timestamp
atomically**: accept all three, or reject the whole item with `xmlda.ErrNotSupported`. Partially applying
them (e.g. writing the value but silently dropping the supplied quality) is a specification violation, not
a graceful degradation.

`WriteOutcome.Clamped` reports whether you clamped an out-of-range value to the item's valid range — a
clamped write still counts as success, surfaced to the client as `S_CLAMP`, not an error.

A nil `Writer`, or `server.Config.ReadOnly = true`, makes every `Write` item resolve to `E_ACCESS_DENIED`
**without your backend being called at all** — the global read-only switch the specification itself
recommends (§2.8).

## `Browser` — optional

```go
Browse(ctx context.Context, req BrowseRequest) (BrowseResult, error)
```

`BrowseRequest.ContinuationPoint`/`BrowseResult.ContinuationPoint` are **your own private, opaque cursor** —
never re-implement continuation-point *filter-consistency* validation yourself. Before your cursor reaches
the wire the server wraps it as

```
<hex HMAC-SHA256>:<expiry unix seconds>:<your cursor>
```

where the MAC is keyed with a 32-byte random key generated per `server.Handler` and covers the expiry, the
cursor, and a SHA-256 digest of the request's filter fields (`ItemName`/`ItemPath`/`Filter`/
`ElementNameFilter`/`VendorFilter`/`ReturnAllProperties`/`ReturnPropertyValues`/`PropertyNames`). A continued
call whose filters changed, whose token this process did not issue, or whose token has outlived
`Config.ContinuationPointTTL` (default 10 minutes) is rejected with `E_INVALIDCONTINUATIONPOINT` before your
`Browse` is even called (see `server/continuation.go`). You only ever see your own cursor half, exactly as
you issued it.

`MaxElementsReturned` is deliberately **not** part of the digest: a continuation point denotes a position in
the result set, not a page size, so a client may legitimately change its page size between calls.

**The MAC is an authenticity guarantee, not a validity one — keep validating the cursor.** It tells you the
cursor is one *this* server process handed out, for *these* filters, recently. It does not tell you the
cursor still makes sense: a token can be replayed any number of times inside its TTL, and your address space
may have changed underneath it in the meantime. So if your cursor format could misbehave on unexpected input
(an index or offset you would otherwise trust, a slice index, a key, a path), range-check and
existence-check it on your side and return an error or an empty page rather than dereferencing it blindly.
Because the key is per-process and never persisted, tokens also stop working across a restart or between
instances — which is correct, since a cursor is only meaningful to the live backend that issued it, and
clients must already handle `E_INVALIDCONTINUATIONPOINT` by restarting the browse.

A `BrowseElement` with `Ref == nil` is a non-actionable "hint" node (`IsItem` true but no addressable
identity) — set it only if your address space genuinely has such nodes; most backends never need to.

## `PropertyReader` — optional

```go
GetProperties(ctx context.Context, reqs []PropertyRequest) ([]Result[[]Property], error)
```

The outer `Result.ResultID` is the per-**item** condition (e.g. `E_UNKNOWNITEMNAME` ⇒ no properties at
all); each `Property.ResultID` is a per-**property** condition (e.g. `E_INVALIDPID` for one unrecognized
property among several valid ones on an otherwise-known item). Use `xmlda.StandardPropertyName(id)` /
the `xmlda.PropX` constants for the standard property IDs (1–8, 100–108); see
[`docs/specification/type-mapping.md`](specification/type-mapping.md).

## Error-mapping mechanism

The two OPC XML-DA error channels are picked automatically by the *shape* of what your backend method
returns — you never choose between them with conditional logic:

- A **plain Go `error`** return from any backend method is always a whole-operation SOAP Fault (there is no
  per-item slot for it). The server applies a deterministic default: `context.DeadlineExceeded` →
  `E_TIMEDOUT`, anything else → `E_FAIL`.
- A **`backend.Result[T].ResultID`** is always a per-item condition (there is no whole-operation slot it
  could occupy) — set it directly to the `xmlda.ErrorCode` that matches the situation (`xmlda.ErrUnknownItemName`,
  `xmlda.ErrReadOnly`, `xmlda.ErrRange`, ...).
- If a whole-operation failure needs to be more specific than the `E_TIMEDOUT`/`E_FAIL` default (e.g.
  "busy" or "access denied" at the whole-operation level), return `&backend.Error{Fault: backend.FaultBusy, Err: err}`
  instead of a bare `error` — the server checks for this via `errors.As` before falling back to the default.

See [`docs/specification/error-mapping.md`](specification/error-mapping.md) for the full standard-code table
and [`docs/architecture/decisions/005-backend-error-mapping.md`](architecture/decisions/005-backend-error-mapping.md)
for the rationale. Never return an error whose message you'd be uncomfortable showing a client verbatim —
whole-operation fault text is always one of the fixed, spec-defined descriptions or a generic message; put
anything more specific into your own logging instead.

## A complete reference implementation

`examples/basic-server/memorybackend/backend.go` implements every interface above (including
`ChangeNotifier`) against a handful of in-memory items, and `examples/basic-server/e2e_test.go` exercises
all of them through a real HTTP round trip. Reading both together is the fastest way to see this contract
satisfied end to end.
