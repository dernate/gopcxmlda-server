# Changelog

This project follows [Semantic Versioning](https://semver.org/). Until a
`v1.0.0` tag exists the exported API is **not** stable: `v0.x` releases may
change it, and each such change is listed here.

## Unreleased

Nothing has been released yet. These entries compare the library with its
earlier public state. Code that uses the library: read *Changed — breaking*.
Clients of a server built with it: read *Changed — behaviour on the wire*.

### Changed — breaking (API and backend contract)

#### Does not compile any more (old → new)

- `backend.BackendError{Fault: backend.FaultBusy}` → `backend.Error{Code: xmlda.ErrBusy}`. `backend.FaultCode` and its constants are gone; any OPC or vendor code can be returned.
- `StatusProvider.GetStatus(ctx, locale string)` → `GetStatus(ctx)`; the locale is in the context (`backend.LocaleFromContext`).
- `PropertyRequest.PropertyIDs []xmlda.PropertyID` → `PropertyRequest.Names []xmlda.QName`; compare with `Property.QName()`.
- `Value.String()` → `Value.StringValue()`.
- `xmlda.NewDuration(s) Value` → `xmlda.NewDuration(s) (Value, error)`.
- `xmlda.RequiresFault` → `server.DefaultRequiresFault`.
- Request, response and other message types of `xmlda` (`xmlda.ReadRequest`, `xmlda.ItemValue`, …), its XML decoding functions and the constants `XSINamespace`, `InterfaceVersion10`, `DefaultMaxElementDepth`, `DefaultMaxNamespaceLength` → no public replacement. `xmlda` holds the vocabulary only.
- Packages `soap` and `subscription` → internal, no public replacement.
- `telemetry.Metrics` has three more methods: `ObserveRequestLatency`, `IncDroppedSamples`, `ObservePollLag`. Embedding `telemetry.NoopMetrics()` covers them.

#### Compiles, but behaves differently

- `xml.Unmarshal` into an `xmlda.Value` returns no error and leaves the value invalid; `Value` and `OPCQuality` no longer have XML methods.
- A backend cannot construct a value of a vendor's type. It can receive one in `Write`, keep it and return it; `Value.Raw` returns a copy.
- `RateRequest.RequestedSamplingRate` can be 0, meaning "the fastest practical rate". `RateRequest.Default` says that the client named no rate.
- Without a `SamplingRateReviser`, a requested rate of 0 means `Config.MinSamplingRate` (100 ms) instead of `DefaultSamplingRate` (1 s). Some clients, gopcxmlda v1.4.0 among them, always send 0, so the backend is read ten times as often.
- A deadband is a percentage of the engineering unit range. The server asks `PropertyReader` for `highEU` and `lowEU`; an item without both reports every change.
- A subscription's backend calls carry the values of the `Subscribe` request's context, so an identity set by middleware reaches polls and `WatchItems`.
- `NewTime` and `NewDate` keep the timezone of their argument (UTC is written as `Z`); use `xmlda.NoTimezone` for none. A written time or date without a timezone arrives in that location.
- After a `Write` with `ReturnValuesOnReply`, the server reads the items back unless the backend reported value, quality and timestamp.
- `ChangeEvent` has a `ResultID`, read like that of `Result`. An event with `Err` or an `E_` code reports a condition until a later event replaces it; the item stays watched.
- An `OPCQuality` value has the new `Kind` `xmlda.KindQuality` instead of `KindUnknown`.
- The typed accessors of `xmlda.Array` return copies.
- `New` and `NewServer` refuse negative values in `Config` fields that cannot be switched off, and settings that contradict each other.
- `server.Server` speaks HTTP/1.1 only and can be started once.

#### What a backend may now fail

- What a backend returns must not be modified afterwards. Its methods are called concurrently. What it is given is its own to keep or change.
- Wrong number of results: every item of the call is `E_FAIL`.
- A `ResultID` that begins with neither `E_` nor `S_` is treated as an error. A missing value without a bad quality is sent with quality `bad`.
- A value next to a bad quality other than `badLastKnownValue` is not sent. A property with an `E_` code has no value.
- A string XML cannot carry (`xmlda.ValidText`), an undefined quality, or a value that is no literal of its type fails its item with `E_FAIL`.
- A property of the vendor's without a `Namespace` is left out.
- An unknown `ServerState` is treated as `failed`; a zero `StartTime` is replaced by the time the handler was created.
- `Browse` returning more than `MaxElementsReturned`: the list is cut, the cursor dropped, an error logged.
- A `Browse` of an unknown branch, or with an unusable filter or cursor, is expected to return an `*backend.Error`, not an empty result.
- `runtime.Goexit` in a backend call counts as a panic.
- The `backendtest` conformance suite checks much more, so a backend that passed before may fail. See *Added*.

### Changed — behaviour on the wire

#### Faults and result codes

- SOAP 1.2 faults have `Code/Value` `Sender` or `Receiver` and carry the OPC code in `Subcode`.
- Every SOAP fault is sent with HTTP 500, SOAP 1.2 `Sender` faults included. This departs from the SOAP 1.2 HTTP binding, because .NET clients show no fault for a 400.
- A request beyond `MaxConcurrentRequests` or `MaxConcurrentPolledRefresh` gets `E_OUTOFMEMORY` instead of `E_BUSY`, which now only refers to a concurrent polled refresh.
- A `Read`, `Write` or `Subscribe` without items is an `E_FAIL` fault instead of an empty success.
- Every fault and vendor code has a text, in the locale of the request; `Config.ErrorText` is asked for faults too.
- A request is answered in the SOAP version of its envelope, also if it is refused before being read.
- A number that does not fit the requested or written type is `E_RANGE` instead of `E_BADTYPE`.
- An empty `Body` is a malformed request, not `E_NOTSUPPORTED`.
- The server says when a failed or late `Write` may have taken effect.

#### Values

- Items of type `time` and `date` are sent as `xsd:dateTime`, `duration` as `xsd:string`, each with a `ValueTypeQualifier`. Properties and `ArrayOfAnyType` elements keep their own type.
- A nil value is sent by omitting `Value`, for write-only items too.
- A failing item carries quality `bad`; a successful `Write` does not report one.
- An item without a timestamp from the backend has none, instead of the year 1.
- `ReqType` converts between numbers, booleans, strings and dates. Integers round half to even; numbers become the shortest decimal string (`1.5`, not `1.5E0`). See `Value.ConvertTo`.
- `Write` with `ReturnValuesOnReply` returns what a `Read` directly afterwards would.
- A `Write` of quality or timestamp without a value is `E_NOTSUPPORTED`.
- `RevisedLocaleID` names the locale that was used, `""` for the invariant one. `de-AT` can be served by `de` or `de-DE`.
- `RequestDeadline` is enforced while the backend works: unfinished items are `E_TIMEDOUT`.

#### Requests

- Values from a client must be XML Schema literals, else `E_BADTYPE` and nothing is written. Also accepted: `true`/`false` in any letter case, and `nan`, `inf`, `infinity` in any case (infinities with a sign).
- Request attributes must be literals too: `T`, `F`, padded enumeration values or a date alone as `RequestDeadline` are refused.
- A blank attribute counts as missing, except `LocaleID`, where it asks for the invariant locale.
- Types that XML Schema and OPC XML-DA do not define, and `ENTITY`, `ENTITIES`, `NOTATION`, `ID`, `IDREF`, `IDREFS`, are `E_BADTYPE`.
- A `ValueTypeQualifier` can supply the type of a `Value` that states none.
- Refused as a whole: duplicate attributes, several root elements or `Body` elements, repeated `Options` or `ItemList`, redefined `xml` or `xmlns` prefixes, character references to characters XML forbids.
- Elements of a foreign namespace are ignored.
- `mustUnderstand` header blocks are answered with a `MustUnderstand` fault; SOAP 1.2 names them in `NotUnderstood`.
- UTF-16, ISO-8859-1 and Windows-1252 are accepted, also when only `Content-Type` names the charset.

#### Subscriptions, Browse and HTTP

- With `ReturnValuesOnReply="false"` the first polled refresh delivers every initial value.
- A `SubscribeResponse` lists only items with a condition unless values were asked for. An item whose value the server did not get to is not an error; the value follows with the next refresh (meanwhile `badWaitingForInitialData`, if values were asked for).
- An item with a revised sampling rate has `S_UNSUPPORTEDRATE` and is not reported as bad. The list's `RevisedSamplingRate` is that of the fastest item, or the requested list rate if longer.
- `SubscriptionPingRate` is capped at `MaxSubscriptionPingRate` (24 h); the client is not told.
- A value too large for any reply is `E_OUTOFMEMORY` for its item instead of a fault for the refresh. Values that do not fit together are spread over several refreshes; with `ReturnAllItems` those without room are `E_OUTOFMEMORY` until then.
- In a `Read`, items beyond what the server spends on checking the values of one reply are `E_OUTOFMEMORY`.
- `Browse` and `GetProperties` find vendor properties by qualified name and accept standard names without a prefix.
- `GetProperties` and `Browse` leave `ReturnErrorText` off by default; `ReturnErrorText="false"` omits the `Errors` list.
- `ReturnDiagnosticInfo="true"` always yields the element, blank if there is nothing to say.
- Requests from another web origin get 403; OPC clients send no `Origin` and are not affected.
- `GET` gets 405 with `Allow`, a non-XML `Content-Type` 415, a request body that arrives too slowly 408.

### Fixed — data loss and correctness

- A success code (`S_CLAMP`, …) no longer suppresses a subscribed item's value.
- Polled items are sampled at their own rate; many samples were skipped on a real clock.
- Changes are kept when a refresh reply is not delivered. `DataBufferOverflow` and `S_DATAQUEUEOVERFLOW` report those that were dropped.
- A failed or hung poll is reported on the items it read, instead of the last value staying `good`.
- A constant `NaN` is not a change.
- `ReturnAllItems` returns current values and timestamps.
- Changes made while a watch is being set up, and the order of late events, are preserved.
- A deadband applies to arrays; outside 0–100 it is `E_RANGE`.
- `ReqType` narrowing no longer yields `INF` or loses digits of large decimals.
- One value the server cannot send, a mistyped array element or a bad qualifier costs its item, not the whole response.
- `time` and `date` keep their timezone; missing strings in `ArrayOfString` stay missing.
- `Browse` never returns a continuation point that skips elements.
- A value of a vendor's type is sent back as well-formed XML, with its namespaces.

### Fixed — concurrency and resource handling

- `Subscribe` racing `Shutdown` could panic.
- A backend that ignores its context no longer holds request slots for ever (`Config.BackendTimeout`).
- Stuck backend calls made for subscriptions are limited, and one dead item no longer stalls healthy ones.
- A hanging `GetStatus` no longer piles up goroutines; a backend that stopped answering is reported as unreachable.
- A subscription whose handle the client never received is cancelled.
- The budget for buffered samples no longer leaks when subscriptions end.
- One cancelled handle no longer ends a refresh of several subscriptions.

### Fixed — protocol conformance

- Replies the schema of the specification rejected are fixed; an unqualified QName no longer emits `xmlns=""`. The content of `xsd:anyType` and of vendor types is not checked against a schema.
- A qualified fault code's prefix is also declared on the envelope, for parsers that resolve it there.
- Empty `RequestDeadline`, `HoldTime` and `Timestamp` attributes no longer fault the request.
- Schema-legal nil array elements are accepted.
- A refresh naming invalid handles lists `E_NOSUBSCRIPTION` in `Errors`; its text is that of the specification.
- A refresh with a hold time reports the server state at the time of the reply.

### Security and resource limits

- New limits: `MaxIdentifierLength` (1024 bytes), `MaxResponseBytes` (32 MiB), `MaxBufferedBytes` (256 MiB, all requests together), `MaxElementDepth` (64).
- Long polls have their own budget, `MaxConcurrentPolledRefresh` (three quarters of `MaxConcurrentRequests`).
- `BodyReadTimeout` and `ResponseWriteTimeout` (30 s each) bound what a slow client can occupy.
- `Subscribe` and polls are bounded by `MinSamplingRate` and `MaxSubscriptionPingRate`; `GetProperties` by items times property names.
- `AllowedOrigins` and `AllowedHosts` control browser access and DNS rebinding.
- The example server listens on loopback only.
- Log entries about single items, unreadable texts and TLS handshakes are limited; a client cannot hide a certificate problem among them.

### Added

- `server.Config`: the limits above, `BackendTimeout` and `MaxConcurrentPolledRefresh`.
- `server.Server`: `TLSConfig`, `Middleware`, `Serve`, `Stats`, `HealthHandler`. `server.Handler`: `Stats`, `HealthHandler`.
- `backend`: `LocaleFromContext`, `RequestedLocaleFromContext` (and `ContextWith…` for tests), `ChangeEvent.ResultID` and `DiagnosticInfo`, `Property.QName`, `RateRequest.Default`.
- `xmlda`: `Value.ConvertTo` with `ConversionError`; `CheckEncodable` on `Value` and `OPCQuality`; `ValidText`; `NewNullableStringArray` and `Array.NullableStrings`.
- `xmlda`: `KindQuality`, `NewQualityValue`, `Value.Quality`, and constants for the standard properties `accessRights` (`AccessRights…`) and `euType` (`EUType…`).
- `backendtest` checks result order, codes, encodable values, writes, `Browse` paging and filters, push, cancellation and modified results. **It writes to `Fixture.WritableItem`**, also a value of the wrong type, and restores it only as far as the backend allows: run it against a test instance, never a live plant.
- The example backend keeps an item's type and range on `Write`, understands DA name filters, and falls back to polling when a watcher lags.

### Performance

- Comparing large arrays between polls copies nothing: one poll of 200 items holding the same 50,000-element `ArrayOfAnyType` went from 13.8 s and 4.2 GB allocated to under 1 ms.
- Namespace prefixes are declared once on the SOAP envelope instead of on every element, which shrinks large responses considerably.

### Testing

- Foreign clients drive the server in Docker: pyopcxmlda 0.1.3, the Haskell client [olafklinke/opc-xml-da-client](https://github.com/olafklinke/opc-xml-da-client) (commit `8a49b61`, SOAP 1.2) and zeep 4.3.1, which is a generic SOAP stack. The only Go client tested is gopcxmlda v1.4.0. No .NET client is tested.
- Every reply the test suites produce is validated with `xmllint` (`go run ./internal/schemacheck`).
- Fuzz targets cover request parsing, value codecs, namespaces, literals, faults and the HTTP handler.
- A separate module builds a server from the public packages alone.
- CI runs Go 1.26.x and 1.27.x, `govulncheck` and a `go mod tidy` check. The minimum Go version is 1.26.0.

### Documentation

- The package documentation of `backend` states who may modify what; that of `backendtest` lists what the suite cannot detect.
- `testdata/schema/README.md` states the origin and terms of the schema files.
