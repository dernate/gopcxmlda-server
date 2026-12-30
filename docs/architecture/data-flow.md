# Data Flow

## A request

`Handler.ServeHTTP` in `server/handler.go` does the following, in this order. A rejection ends the request.

| Step | Rejection |
|---|---|
| Note the receipt time. Wrap the response writer: every response has a write deadline (`deadlineWriter`, `Config.ResponseWriteTimeout`), and a panic anywhere below becomes an `E_FAIL` fault. | |
| Set the read deadline for the body (`Config.BodyReadTimeout`). | |
| Check host and origin, and answer a CORS preflight (`server/origin.go`). | HTTP 403 |
| Method must be `POST`. | HTTP 405 |
| Take a slot of `Config.MaxConcurrentRequests`. | `E_OUTOFMEMORY` fault |
| `Content-Type`, if there is one, must be `text/xml`, `application/soap+xml` or `application/xml`. | HTTP 415 |
| Read the body, bounded by `Config.MaxRequestBodyBytes` and accounted against `Config.MaxBufferedBytes` (`server/budget.go`). | `E_OUTOFMEMORY` fault; HTTP 408 or 400 |
| Reserve what decoding takes. | `E_OUTOFMEMORY` fault |
| The `Content-Type` as a name of the encoding (`internal/wire/contenttype.go`): several header lines are identical, at most 1024 bytes, no `charset*` parameter, and a header that cannot be read does not contain "charset". | client fault |
| First pass over the document (`internal/wire/namespace.go`, `charset.go`): character set, bytes legal in the encoding, well-formedness, no document type or other markup declaration, namespace prefixes by position, nesting depth, items per list, length of namespace names. | SOAP fault |
| The namespace of the `Envelope` is that of SOAP 1.1, of SOAP 1.2, or none ([ADR-022](decisions/022-envelope-and-markup.md)). | `VersionMismatch` fault, in the form the `Content-Type` names |
| The `Envelope` has a `Body` in its namespace, and nothing else it may not hold (`envelopeStructureError`). | client fault |
| Find the operation in the SOAP body (`internal/wire/dispatch.go`). The reply uses the SOAP version of the request. | client fault; `E_NOTSUPPORTED` for an unknown operation |
| For `SubscriptionPolledRefresh`, take a slot of `Config.MaxConcurrentPolledRefresh`. | `E_OUTOFMEMORY` fault |
| Set the context deadline: `Config.RequestTimeout`; for a refresh, `Config.MaxPolledRefreshWait` plus 5 s. | |
| A `RequestDeadline` that had passed at receipt. | `E_TIMEDOUT` fault |
| Get the server state: `Backend.Status.GetStatus`, reused for `Config.StatusCacheTTL` (not for `GetStatus`). | fault |
| `Config.RequiresFault` (`DefaultRequiresFault`, `server/requiresfault.go`). | `E_SERVERSTATE` or the hook's code |

The operation is not taken from `SOAPAction`; a header that names another operation is only logged.

## An operation

Each operation has a file in `server`. It decodes the body into the request type of `internal/wire`, chooses
the locale (`server/opcontext.go`), checks limits and identifiers (`server/limits.go`), calls the backend and
builds the response.

| Operation | File | Calls |
|---|---|---|
| GetStatus | `getstatus.go` | `Status.GetStatus`, again with the locale if the client named one |
| Read | `read.go` | `Reader.Read` |
| Write | `write.go`, `readback.go` | `Writer.Write`; then `Reader.Read` if values are to be returned and the outcome does not have them |
| Browse | `browse.go`, `continuation.go` | `Browser.Browse`. The continuation point is signed, and bound to the request's filters and an expiry time |
| GetProperties | `getproperties.go` | `Properties.GetProperties` |
| Subscribe | `subscribe.go` | the engine's `Create` |
| SubscriptionPolledRefresh | `refresh.go` | the engine's `PolledRefreshFunc` |
| SubscriptionCancel | `cancel.go` | the engine's `Cancel` |

A malformed item (a bad literal, an identifier over `Config.MaxIdentifierLength`) gets its own `ResultID` and
is not sent to the backend; the others are processed.

### Backend calls

The calls of `GetStatus`, `Read`, `Write`, `Browse` and `GetProperties` requests go through `observeBackend`
(`server/itemvalue.go`). The calls for a `Subscribe` are made by the engine, with other limits
([subscription-model.md](subscription-model.md#slow-and-hung-backends)). For the request calls:

- The call runs on its own goroutine. The server stops waiting when the context ends or after
  `Config.BackendTimeout`, and reports `E_TIMEDOUT`; the call itself cannot be stopped. With a negative
  `BackendTimeout` the server waits for as long as the call takes. The context of a call that is given up is
  cancelled, and that of the status fetch when it ends (`TestBackendTimeout_CancelsTheContextOfTheCall`,
  `TestBackendTimeout_StatusFetchesLeaveNothingBehind`).
- A panic is recovered, logged and answered with a fault. A call that ends its goroutine
  (`runtime.Goexit`) is treated as a panic. A panic after the server has given up is logged.
- There is no limit on the calls of `Read`, `Write`, `Browse`, `GetProperties` and `GetStatus` that were given
  up and have not returned ([server configuration](../server-configuration.md#device-load)).
- A `RequestDeadline` that passes during a call turns the items without a result into `E_TIMEDOUT`
  (`server/deadline.go`).
- A result list that does not have one entry per requested item fails every item with `E_FAIL`
  (`server/errors.go`).

### From results to a response

- `hasUsableValue` (`server/itemvalue.go`): a value goes with no code or an `S_` code, not with an `E_` code.
- The quality decides whether a value is sent (`internal/quality`).
- A requested type (`ReqType`) is applied (`server/coerce.go`); a value that cannot be converted gives the
  item an error code.
- A result code or namespace that no reply can carry is replaced
  ([ADR-018](decisions/018-unsendable-result-codes.md)).
- The codes of all items make one `Errors` list; `Config.ErrorText` supplies texts (`server/texts.go`).
- The work spent on values that do not go into the reply is bounded (below).

### Sending

The response is encoded into a buffer bounded by `Config.MaxResponseBytes` and the memory budget, with the
namespaces declared on the envelope. A reply that does not fit is answered with an `E_OUTOFMEMORY` fault,
with these exceptions:

- `Write` checks before writing that the results alone fit, and afterwards shortens the reply.
- A refresh leaves changes out or for the next call (below).

Checking values that do not go into a reply (unusable, converted, or XML content) is bounded by the size a
reply can have (`server/replyvalues.go`). Beyond that bound no further value is looked at: those items get
`E_OUTOFMEMORY` in an otherwise normal reply. A `Subscribe` reply says nothing of such an item, and its value
comes with the first refresh.

If the reply to a `Subscribe` cannot be delivered, the new subscription is cancelled.

### Faults

Faults are built in `server/errors.go` and written by `writeFault` (`server/handler.go`). The standard text of
a code is exchanged for that of `Config.ErrorText`; a text that says what in particular was wrong stays as it
is written. A text is bounded in length and never contains a backend's error text. Every SOAP fault has HTTP
status 500 ([ADR-016](decisions/016-fault-http-status.md)). A SOAP 1.2 fault with an OPC code has `Sender` or
`Receiver` as `Code` and the OPC code as `Subcode`; a fault that has only a SOAP code (an unreadable request,
`MustUnderstand`, `VersionMismatch`) has no `Subcode`.

## A subscribed value

Files are in `internal/subscription` unless named otherwise. [subscription-model.md](subscription-model.md)
has the rules.

```
 Subscribe          create.go: initial Read, sampling rates, deadbands, handle
    │
    ├─ Reader has ChangeNotifier ──► push.go: WatchItems, one goroutine receives ChangeEvents
    │                                order.go: puts them in the order of their timestamps
    │
    └─ otherwise ──────────────────► poll.go: one timer per subscription reads the items that are due
    │                                calls.go: limits on calls inside the backend
    │                                suspects.go: items whose read hung
    ▼
 change detection   poll.go: value, quality or result code differs; deadband relative to the last
    │               value reported
    ▼
 buffer             the latest change, or with EnableBuffering all of them up to a limit
    ▼
 refresh            refresh.go: wait until HoldTime, then up to WaitTime for a change;
    │               take what is buffered
    ▼
 reply              server/refresh.go; reduce.go if it does not fit
    ▼
 delivered?         yes: the changes are dropped from the buffer. No: the next refresh reports them.
```

- A refresh that names a subscription which another refresh is using gets `E_BUSY`.
- `HoldTime` beyond `Config.MaxPolledRefreshWait` is shortened to it, or refused with `E_INVALIDHOLDTIME` if
  `Config.StrictHoldTime` is set; `WaitTime` is limited so that both together stay within that bound.
- A reply that would be too large is made to fit: the oldest changes are left out (`DataBufferOverflow`),
  and items for which there is no room at all wait for the next refresh. A value that no reply has room for
  is replaced by `E_OUTOFMEMORY` for that item.
- The server sends everything but the end of the reply, frees the subscriptions, and then completes it, so
  that the client's next refresh is not refused as busy.
