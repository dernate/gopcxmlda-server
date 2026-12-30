# Public API

The public packages are `server`, `backend`, `backend/backendtest`, `xmlda`, `clock`, `clock/clocktest` and
`telemetry`. `go doc -all <package>` has the full reference; this page gives the shape of it.
The other packages of the library are below `internal/`; the example program under `examples/basic-server`
is neither (see [package-structure.md](package-structure.md)).

There has been no release. The API may still change before 1.0.

## `server`

| Purpose | Names |
|---|---|
| Build a handler to mount in an application's own HTTP server | `New(Deps, Config) (*Handler, error)`, `Handler.ServeHTTP` |
| Or let the library run the HTTP server (HTTP/1.1 only, serves once) | `NewServer(addr, Deps, Config) (*Server, error)`; `Server.Start`, `Serve(ln)`, `Shutdown`, `Handler`; fields `TLSConfig`, `Middleware` |
| Dependencies | `Deps{Backend, Clock, Logger, Metrics}`; only `Backend` is required |
| Shut a handler down | `Handler.BeginShutdown`, `Handler.Shutdown(ctx)` |
| Observe | `Handler.HealthHandler`, `Handler.Stats`, `Server.HealthHandler`, `Server.Stats`, `Stats` |
| Server state rules | `DefaultRequiresFault`, `Config.RequiresFault` |
| Settings | `Config`, `Config.WithDefaults` |

The fields of `Config` fall into these groups ([server-configuration.md](../server-configuration.md) is the
reference for them):

- Size of requests and replies: `MaxRequestBodyBytes`, `MaxResponseBytes`, `MaxBufferedBytes`,
  `MaxElementDepth`, `MaxIdentifierLength`, `MaxItemsPerRequest`, `MaxBrowseElements`.
- Concurrency: `MaxConcurrentRequests`, `MaxConcurrentPolledRefresh`, `MaxConcurrentPolls`,
  `MaxConcurrentBackendCalls`.
- Subscriptions: `MaxConcurrentSubscriptions`, `MaxItemsPerSubscription`, `MaxTotalSubscribedItems`,
  `MaxBufferedSamplesPerItem`, `MaxTotalBufferedSamples`, `DefaultSubscriptionPingRate`,
  `MaxSubscriptionPingRate`, `DefaultSamplingRate`, `MinSamplingRate`, `ReapInterval`,
  `ReapGraceMultiplier`, `MaxPolledRefreshWait`, `StrictHoldTime`.
- Time: `RequestTimeout`, `BackendTimeout`, `PollTimeout`, `BodyReadTimeout`, `ResponseWriteTimeout`,
  `ReadHeaderTimeout`, `ReadTimeout`, `IdleTimeout`, `StatusCacheTTL`, `ContinuationPointTTL`.
- Behaviour and access: `ReadOnly`, `AllowedOrigins`, `AllowedHosts`, `ErrorText`, `RequiresFault`.

## `backend`

| Purpose | Names |
|---|---|
| What an application supplies | `Backend{Status, Reader, Writer, Browser, Properties}`; `Status` and `Reader` are required (`Validate`, `ErrMissingStatus`, `ErrMissingReader`) |
| The interfaces | `StatusProvider`, `Reader`, `Writer`, `Browser`, `PropertyReader` |
| Optional, found on the `Reader` | `ChangeNotifier` (push), `SamplingRateReviser` |
| Requests | `ItemRef`, `ReadRequestItem`, `WriteRequestItem`, `WatchRequest`, `RateRequest`, `BrowseRequest`, `PropertyRequest` |
| Results | `Result[T]`, `ItemSample`, `WriteOutcome`, `BrowseResult`, `BrowseElement`, `Property`, `ChangeEvent`, `ServerStatus` |
| Errors | `Error{Code, Err}`, `ErrorCodeFor` |
| Locale of a call | `LocaleFromContext`, `RequestedLocaleFromContext`, `ContextWithLocale`, `ContextWithRequestedLocale` |

Who may change what: what a backend returns, or sends in a `ChangeEvent`, it must not change afterwards,
because the server reads it after the method has returned. What the server hands to a backend method is the
backend's from then on: it may keep it and change it. An `xmlda.Value` cannot be changed and may be shared
freely. [backend-implementation.md](../backend-implementation.md) describes the contract.

## `backend/backendtest`

`Run(t, newFixture)` with a `Fixture{Backend, ReadableItem, UnknownItem, WritableItem, WriteValue,
BrowseRoot, Cleanup}` checks a backend against the contract. It **writes** to the writable item of the
fixture, so it is for a test instance. The package documentation says what it does and what it cannot detect.

## `xmlda`

| Purpose | Names |
|---|---|
| Values | `Value`, `Kind`, `ScalarType`; `NewBool` … `NewUint64`, `NewString`, `NewBytes`, `NewDecimalValue`, `NewDateTime`, `NewDate`, `NewTime`, `NewDuration`, `NewQNameValue`, `NewQualityValue`, `NewNil`, `NewArrayValue`; typed accessors (the three date and time types share `Time`), `Equal`, `ConvertTo`, `IsValid`, `IsNil`, `IsUnknown`, `CheckEncodable` |
| Arrays | `Array` with a constructor and an accessor per element type (an array of bytes is `NewBytes`) |
| Decimals | `Decimal`, `NewDecimal`, `NewDecimalFromFloat64` |
| Vendor types | `RawValue`, returned by `Value.Raw` |
| Quality | `OPCQuality`, `NewQuality`, `NewGoodQuality`, `QualityField`, `LimitField` |
| Result codes | `ErrorCode`, the standard codes, `StandardErrorText` |
| Names | `QName`, `PropertyID`, `StandardPropertyName`, `Namespace`, `XSDNamespace` |
| Other vocabulary | `ServerState`, `BrowseFilter`, `AccessRights…` and `EUType…` constants, `NoTimezone` |
| Errors of values | `TypeError`; `ConversionError`, whose two reasons `errors.Is` tells apart: `ErrNotConvertible`, `ErrValueOutOfRange` |
| Checks | `ValidText`, `ValidDuration` |

A `Value` cannot be changed after it is made: constructors copy slices, and accessors return copies.

## `clock`, `clock/clocktest`, `telemetry`

- `clock.Clock` (`Now`, `After`, `NewTimer`, `AfterFunc`, `Sleep`), `clock.Timer` (`Stop`, `Reset`, `C`),
  `clock.Real`.
- `clocktest.New(start)` returns a `*Fake` with `Advance`, `Set`, `WaitForPending` and `PendingCount`.
- `telemetry.Logger` (`Debug`, `Info`, `Warn`, `Error`; `*slog.Logger` satisfies it), `telemetry.Metrics`,
  `NoopLogger`, `NoopMetrics`.

## What is not public

- **The requests and responses, and everything that reads or writes XML** (`internal/wire`, `internal/soap`),
  and the subscription engine (`internal/subscription`). They are how the server works, and can change without
  changing this API.
- **A constructor for a value of a vendor's type.** A backend can receive one in `Write`, look at it with
  `Kind`, `TypeName` and `Raw`, keep it, compare it and return it; `NewNil` makes a nil one. It cannot make
  one with content, so it cannot restore one that it stored outside the process. `CheckEncodable` can promise
  that a value can be sent because such content has always come through the server's decoder.
- **XML marshalling of `xmlda.Value`.** The type has no methods that write or read XML. Its one method for
  decoding, `UnmarshalText`, only returns an error, so that `xml.Unmarshal` and `json.Unmarshal` do not leave
  an empty `Value` unnoticed; `xml.Marshal` of one writes an empty element.
