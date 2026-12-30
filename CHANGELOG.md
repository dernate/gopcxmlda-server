# Changelog

This project follows [Semantic Versioning](https://semver.org/). Until a
`v1.0.0` tag exists the exported API is **not** stable: `v0.x` releases may
change it, and each such change is listed here.

## Unreleased

Nothing has been released yet. These entries compare the library with the
`dev1` branch as it was at commit d6df396 (2026-09-04), the last state before the
work towards the first beta. Code that uses the library: read
*Changed — breaking*. Clients of a server built with it: read
*Changed — behaviour on the wire*.

### Changed — breaking (API and backend contract)

#### Does not compile any more (old → new)

- `backend.BackendError{Fault: backend.FaultBusy}` → `backend.Error{Code: xmlda.ErrBusy}`. `backend.FaultCode` and its constants are gone; any OPC or vendor code can be returned.
- `StatusProvider.GetStatus(ctx, locale string)` → `GetStatus(ctx)`; the locale is in the context (`backend.LocaleFromContext`).
- `PropertyRequest.PropertyIDs []xmlda.PropertyID` → `PropertyRequest.Names []xmlda.QName`; compare with `Property.QName()`.
- `Value.String()` → `Value.StringValue()`.
- `xmlda.NewDuration(s) Value` → `xmlda.NewDuration(s) (Value, error)`.
- `xmlda.RequiresFault` → `server.DefaultRequiresFault`.
- Request, response and other message types of `xmlda` (`xmlda.ReadRequest`, `xmlda.ItemValue`, …), its XML functions (`NewDocument`, `NewDocumentLimited`, `Decode`, `IdentifyOperation`, `MergeItemParams`, `ResponseNamespaces`, `DeclareAncestorNamespaces`, `DedupeErrors`, …) and the constants `XSINamespace`, `InterfaceVersion10`, `DefaultMaxElementDepth` → no public replacement. `xmlda` holds the vocabulary only.
- Packages `soap` and `subscription` → internal, no public replacement.

#### Compiles, but behaves differently

- `Value` and `OPCQuality` no longer have XML methods. Decoding into an `xmlda.Value` with `encoding/xml` or `encoding/json` is an error (`Value.UnmarshalText` always returns one), so a struct that embeds a `Value` cannot be decoded as a whole; `xml.Marshal` of a `Value` writes an empty element and returns no error.
- A backend cannot construct a value of a vendor's type. It can receive one in `Write`, keep it and return it; `Value.Raw` returns a copy.
- `RateRequest.RequestedSamplingRate` can be 0, meaning "the fastest practical rate". `RateRequest.Default` says that the client named no rate.
- Without a `SamplingRateReviser`, a requested rate of 0 means `Config.MinSamplingRate` (100 ms) instead of `DefaultSamplingRate` (1 s). Clients send 0 when no rate is set (gopcxmlda v1.4.0 does for every item whose caller sets none); with a polling backend and default settings such items are read ten times as often.
- A deadband is a percentage of the engineering unit range. The server asks `PropertyReader` for `highEU` and `lowEU`; an item without both reports every change.
- `NewTime` and `NewDate` keep the timezone of their argument (UTC is written as `Z`); use `xmlda.NoTimezone` for none. A written time or date without a timezone arrives in that location.
- After a `Write` with `ReturnValuesOnReply`, the server reads the items back unless the backend reported value, quality and timestamp.
- `ChangeEvent` has a `ResultID`, read like that of `Result`. An event with `Err` or an `E_` code reports a condition until a later event replaces it; the item stays watched.
- `New` and `NewServer` refuse negative values in `Config` fields that cannot be switched off, and settings that contradict each other.
- `server.Server` speaks HTTP/1.1 only and can be started once.

#### What a backend may now fail

- What a backend returns must not be modified afterwards. Its methods are called concurrently. What it is given is its own to keep or change, except that the `PropertyRequest`s of one call can share their `Names`.
- Wrong number of results from `Read`, `Write` or `GetProperties`: every item of the call is `E_FAIL`.
- A `ResultID` that begins with neither `E_` nor `S_` is treated as an error. An item without any value (the zero `Value`) and without a bad quality is sent with quality `bad`.
- A value next to a bad quality other than `badLastKnownValue` is not sent. A property with an `E_` code has no value.
- A value with a string XML cannot carry (`xmlda.ValidText`), an undefined quality, or a value that is no literal of its type fails its item with `E_FAIL`. Such characters in other strings (diagnostics, names, descriptions, status texts) are sent as U+FFFD and logged.
- A property of the vendor's without a `Namespace` is left out.
- An unknown `ServerState` is treated as `failed`; a zero `StartTime` is replaced by the time the handler was created.
- `Browse` returning more than `MaxElementsReturned`: the list is cut, the cursor dropped, an error logged.
- A `Browse` of an unknown branch, or with an unusable filter or cursor, is expected to return an `*backend.Error`, not an empty result.
- `runtime.Goexit` in a backend call counts as a panic.
- `Read` and the events of an item have to take their timestamps from the same clock, and a `Read` must not be behind events already sent; otherwise changes are dropped or a client is left with an old value. The order in which events are sent is free.
- A `Writer` supports a quality and a timestamp for an item both or neither (§3.4.1, p.52). With a quality other than good the value written is ignored: quality and timestamp are set and the item keeps its value. The example backend does so.
- The `backendtest` conformance suite checks much more, so a backend that passed before may fail. See *Added*. Among other things it is an error if the event for a written value is older than the `Read` made before the `Write`.

### Changed — behaviour on the wire

#### Faults and result codes

- SOAP 1.2 faults have `Code/Value` `Sender` or `Receiver` and carry the OPC code in `Subcode`.
- Every SOAP fault is sent with HTTP 500, SOAP 1.2 `Sender` faults included. This departs from the SOAP 1.2 HTTP binding, because .NET clients show no fault for a 400.
- A request beyond `MaxConcurrentRequests` or `MaxConcurrentPolledRefresh` gets `E_OUTOFMEMORY` instead of `E_BUSY`, which now only refers to a concurrent polled refresh.
- A `Read` or `Write` without items is an `E_FAIL` fault instead of an empty success.
- Every fault and vendor code has a text: that of `Config.ErrorText` for the request's locale, else a built-in English one. Refusals for lack of capacity do not ask `Config.ErrorText`.
- A request that the server processes is answered in the SOAP version of its envelope. One that it refuses
  without processing the envelope is answered in that version too if the envelope can be made out and is one
  the server would process, and otherwise as the `Content-Type` says ([the
  rule](docs/specification/error-mapping.md#faults-on-the-wire)).
- A number that does not fit the requested or written type is `E_RANGE` instead of `E_BADTYPE`.
- An empty `Body` is a malformed request, not `E_NOTSUPPORTED`.
- The server says when a failed or late `Write` may have taken effect.

#### Values

- Items of type `time` and `date` are sent as `xsd:dateTime`, `duration` as `xsd:string`, each with a `ValueTypeQualifier`. Properties and `ArrayOfAnyType` elements keep their own type.
- A nil value is sent by omitting `Value`, for write-only items too.
- An item without a timestamp from the backend has none, instead of the year 1.
- `ReqType` converts between numbers, booleans and strings, and from dates and times to strings and back. Integers round half to even; numbers become the shortest decimal string (`1.5`, not `1.5E0`). See `Value.ConvertTo`.
- `Write` with `ReturnValuesOnReply` returns what a `Read` directly afterwards would.
- A `Write` of quality or timestamp without a value is `E_NOTSUPPORTED`.
- A request that names no locale gets the default one also if the backend lists the invariant locale, and `RevisedLocaleID` names it; before, such a request got the invariant locale and the reply had no `RevisedLocaleID`. Ask for the invariant locale with `LocaleID=""`.
- `RequestDeadline` is enforced while the backend works: unfinished items are `E_TIMEDOUT`.
- For `Subscribe` and a polled refresh, `RequestDeadline` faults the request only if it had passed when the request was received. Items a `Subscribe` did not read in time are `E_TIMEDOUT`.

#### Requests

- Values from a client must be XML Schema literals, else that item is `E_BADTYPE` (out of range: `E_RANGE`) and is not written. Also accepted: `true`/`false` in any letter case, and `nan`, `inf`, `infinity` in any case (infinities with or without sign).
- Request attributes must be literals too: `T`, `F`, padded enumeration values or a date alone as `RequestDeadline` are refused.
- A blank numeric, boolean, time or enumeration attribute counts as missing. A blank `ItemPath` or `ReqType` overrides the one from the level above; a blank `LocaleID` asks for the invariant locale.
- Types that XML Schema and OPC XML-DA do not define, and `ENTITY`, `ENTITIES`, `NOTATION`, `ID`, `IDREF`, `IDREFS`, are `E_BADTYPE`.
- Refused as a whole: duplicate attributes, several root elements, repeated `Options` or `ItemList`, redefined `xml` or `xmlns` prefixes, character references to characters XML forbids.
- Also refused as a whole: a document type declaration (DOCTYPE), and any other `<!` construct that is no comment and no CDATA section, wherever it stands, inside a value too.
- An `Envelope` in a namespace that is neither that of SOAP 1.1 nor that of SOAP 1.2 is a `VersionMismatch` fault. One without a namespace is read as SOAP 1.1.
- `Header` and `Body` are those in the namespace of the `Envelope`. A request without such a `Body` is refused. Another element beside them is refused anywhere in SOAP 1.2; in SOAP 1.1 and without a namespace it is refused before the `Body` and not read after it.
- In the `Body`, elements of a foreign namespace are skipped, never taken for the protocol's elements of the same name. So a foreign operation is `E_NOTSUPPORTED`, a foreign `ItemList` leaves no items, and a foreign `Value` is `E_BADTYPE`.
- In content that is kept as XML (a value of a vendor type, the content of an `anyType` value), a declaration of a namespace prefix which is no XML name makes the written value `E_BADTYPE`.
- A SOAP 1.2 `MustUnderstand` fault names the header blocks in `NotUnderstood`.
- The `charset` of `Content-Type` now names the encoding, like a byte-order mark and the XML declaration; before, it was ignored. A request is processed only if every name is known and it is the same text in each encoding named. Names are those IANA registers, `utf8`, `ascii` and `cp1252`; other spellings that were read before, such as `iso88591`, `utf_8`, `usascii` and `windows1252`, are refused.
- Also refused as a whole: bytes that are not legal in the encoding, that is invalid UTF-8 anywhere, in UTF-16 an unpaired or misordered surrogate or an odd number of bytes, and in US-ASCII a byte above 0x7F. Before, invalid UTF-8 in a comment or processing instruction was ignored, an unpaired surrogate became U+FFFD, an odd byte was dropped and US-ASCII was read as ISO-8859-1.
- The XML declaration is read by the grammar of XML 1.0, at most 1024 bytes; one that does not match is refused. Before, an encoding written with white space around `=` could be overlooked.
- Also refused: a `Content-Type` over 1024 bytes, header lines that differ, a `charset*` parameter, and a header that cannot be read and contains `charset`. Empty parameters (`;;`) are allowed.
- The bytes 0x80 to 0x9F of Windows-1252 are read as its characters, such as `€`; before, as those of ISO-8859-1.

#### Subscriptions, Browse and HTTP

- With `ReturnValuesOnReply="false"` the first polled refresh delivers every initial value.
- With a `ChangeNotifier`, the server delivers the values of an item in the order of their timestamps (p.18),
  whatever order the events arrive in. An event older than a value of the item already put into a reply, or
  than the value read at the `Subscribe`, is dropped, without `DataBufferOverflow`; the first drop of an item
  is logged as a warning, later ones are counted. A client gets an earlier timestamp after a later one in two
  cases. A refresh with `ReturnAllItems` gives an unchanged value of a watched item the present time, and a
  change that arrives later can carry an earlier one. And a read of the server's own can show that an item's
  time has gone back: that value is delivered with its older timestamp, and the order starts again from there.
  A read of a polled item is always delivered as read; an older read of a watched item only if it follows a
  late event and is not older than that event. Events that overtake each other by up to a second can cost more
  than half of the changes with a client that asks ten times a second, and late events older than what a lost
  reply carried are gone.
- After a late event the server reads that item, one sampling period of the item later, unless an event in
  order comes first; while late events keep following, at growing intervals of up to one minute, or the
  sampling period if that is longer. `Metrics.ObservePollLag` now covers these reads of watched items too.
- The read after `WatchItems` is repeated until each item has been read or has had an event in order. The
  warning for a dropped event is `subscription: a pushed event was dropped, it is older than what can still be
  delivered for the item` (earlier development builds wrote `it is older than a read of the item`). There are
  further warnings for reads of watched items: `subscription: Read of the watched items not called`,
  `subscription: reading the watched items failed`, `subscription: a watched item could not be read, it is
  tried again` and `subscription: a read of a watched item is older than a value known of it, the item's time
  goes back`.
- A `SubscribeResponse` lists only items with a condition unless values were asked for. An item whose value the server did not get to is not an error; the value follows with the next refresh (meanwhile `badWaitingForInitialData`, if values were asked for).
- `Subscribe` rejects with `E_BADTYPE` an item whose value can never be converted to its `ReqType`; if all items are rejected, no subscription is created.
- An item with a revised sampling rate has `S_UNSUPPORTEDRATE` and is not reported as bad. The list's `RevisedSamplingRate` is that of the fastest item, or the requested list rate if longer.
- `SubscriptionPingRate` is capped at `MaxSubscriptionPingRate` (24 h); the client is not told.
- A value too large for any reply is `E_OUTOFMEMORY` for its item instead of a fault for the refresh. Values that do not fit together are spread over several refreshes; with `ReturnAllItems` those without room are `E_OUTOFMEMORY` until then.
- A `HoldTime` in the year 1, which some libraries send for "not set", counts as past instead of being `E_INVALIDHOLDTIME`.
- Items beyond what the server spends on checking the values of one reply are `E_OUTOFMEMORY` in `Read`, `Write` read-back, `Browse` and `GetProperties`.
- Where the server has to say `S_UNSUPPORTEDRATE` (`Subscribe`) or `S_DATAQUEUEOVERFLOW` (refresh), it replaces a success code of the backend for that item.
- A result code of the backend that a reply cannot carry (name impossible in XML, namespace not a URI) is sent as `E_FAIL` if it is an error and left out if it is a success code. The server logs it.
- `Browse` and `GetProperties` find vendor properties by qualified name and accept standard names without a prefix.
- Requests from another web origin get 403; OPC clients send no `Origin` and are not affected.
- A request body that arrives too slowly gets 408.
- The fault of a `Write` that the server gives up before it calls the backend says that the items were not written: for a `RequestDeadline` that has passed, and for a server state that could not be had.

### Fixed — data loss and correctness

- Polled items are sampled at their own rate; many samples were skipped on a real clock.
- Changes are kept when a refresh reply is not delivered. `DataBufferOverflow` and `S_DATAQUEUEOVERFLOW` report those that were dropped.
- A failed or hung poll is reported on the items it read, instead of the last value staying `good`.
- A constant `NaN` in an array is not a change.
- `ReturnAllItems` returns current values and timestamps.
- Changes made while a watch is being set up are no longer lost.
- `ReqType` conversion no longer loses digits of large decimals.
- A value the server cannot encode costs its item, not the whole response.
- `time` and `date` keep their timezone; missing strings in `ArrayOfString` stay missing.
- `Browse` never returns a continuation point that skips elements.
- A value of a vendor's type is sent back as well-formed XML, with its namespaces.

### Fixed — concurrency and resource handling

- Stuck backend calls made for subscriptions are limited, and one dead item no longer stalls healthy ones.
- A backend that stopped answering is reported as unreachable.
- The context of a backend call is cancelled when the server gives the call up, and that of the status fetch when the fetch ends. Before, the first stayed alive until the request ended, and the second was never cancelled.
- A subscription whose handle the client never received is cancelled.
- One cancelled handle no longer ends a refresh of several subscriptions.

### Fixed — protocol conformance

- A refresh naming invalid handles lists `E_NOSUBSCRIPTION` in `Errors`; its text is that of the specification.
- A refresh with a hold time reports the server state at the time of the reply.

### Security and resource limits

- New limits: `MaxIdentifierLength` (1024 bytes), `MaxResponseBytes` (32 MiB) and `MaxBufferedBytes` (all requests together: 256 MiB, more if one request needs it).
- `BodyReadTimeout` and `ResponseWriteTimeout` (30 s each) bound what a slow client can occupy.
- `Subscribe` and polls are bounded by `MinSamplingRate` and `MaxSubscriptionPingRate`.
- `AllowedOrigins` and `AllowedHosts` control browser access and DNS rebinding.
- The example server listens on loopback only.
- Log entries about single items, unreadable texts and TLS handshakes are limited; a client cannot hide a certificate problem among them.

### Added

- `server.Config`: `MaxIdentifierLength`, `MaxResponseBytes`, `MaxBufferedBytes`, `MinSamplingRate`, `MaxSubscriptionPingRate`, `AllowedOrigins`, `AllowedHosts`, `BodyReadTimeout`, `ResponseWriteTimeout`. `MaxItemsPerSubscription` above `MaxTotalSubscribedItems` is refused; its default is the smaller of 1000 and that.
- `server.Server`: `TLSConfig`, `Middleware`, `Serve`, `Stats`, `HealthHandler`. With `TLSConfig`, `ReadHeaderTimeout` also bounds the TLS handshake.
- `backend`: `LocaleFromContext`, `RequestedLocaleFromContext` (and `ContextWith…` for tests), `ChangeEvent.ResultID`, `Property.QName`, `RateRequest.Default`.
- `xmlda`: `Value.ConvertTo` with `ConversionError`, `ErrNotConvertible` and `ErrValueOutOfRange`; `NoTimezone`; `CheckEncodable` on `Value` and `OPCQuality`; `ValidText`; `NewNullableStringArray` and `Array.NullableStrings`.
- `backendtest` checks result order, codes, encodable values, writes, `Browse` paging and `BrowseFilter`, push (the clocks of `Read` and of events included, though not a lag shorter than the time since the item last changed), cancellation and modified results. Among the checks of writes, `WriteBadQualityKeepsTheValue` and `WriteQualityAndTimestampAlike` check the two rules for a quality and a timestamp, and `WriteKeepsTheItemsType` also sees a type that changes with a write applied up to 2 s late. **It writes to `Fixture.WritableItem`**, also a quality that is not good and a value of the wrong type. It restores value, quality and timestamp only as far as the backend allows, with a `NOTE` where it cannot: run it against a test instance, never a live plant.
- `backendtest` waits at most 30 s for a backend call (longer for large reads), with no setting to change it. With large fixtures or slow devices, give `go test` a longer `-timeout`.
- The example backend keeps an item's type and range on `Write`, understands DA name filters, answers a `VendorFilter` with `E_INVALIDFILTER`, and falls back to polling when a watcher lags.
- `xmlda.Value.UnmarshalText`, which always returns an error: decoding into a `Value` fails instead of leaving it empty.
- `server.Config.MaxConcurrentBackendCalls` bounds how many calls are inside the backend of a `Handler` at once, of all methods together (1 for a device that takes one request at a time). Calls wait in the order of coming, within their own timeouts. Default 0: no bound. With a bound, `ObserveBackendLatency` includes the wait, and a `Write` that got no slot is answered `E_TIMEDOUT`, and the text says that the items were not written.

### Performance

- Comparing large arrays between polls copies nothing. One poll of 200 items holding the same stored 50,000-element `ArrayOfAnyType` went from several seconds and about 4 GB allocated to under a millisecond.

### Testing

- Foreign clients drive the server in Docker: pyopcxmlda 0.1.3 (with two parser expressions relaxed, without which it cannot read this server's `Browse` replies and `quality` properties), the Haskell client [olafklinke/opc-xml-da-client](https://github.com/olafklinke/opc-xml-da-client) (commit `8a49b61`, SOAP 1.2) and zeep 4.3.1, which is a generic SOAP stack. The only Go client tested is gopcxmlda v1.4.0. No .NET client is tested.
- Every reply the Go tests produce (not those of the Docker suite) is validated with `xmllint` (`go run ./internal/schemacheck`).
- Fuzz targets cover request parsing, value codecs, namespaces, literals, faults and the HTTP handler.
- A separate module builds a server from the public packages alone.
- CI fuzzes every fuzz target for 35 s on each push and pull request to `main` and `dev1` (`scripts/fuzz.sh`).
- CI runs Go 1.26.x and 1.27.x, `govulncheck` and a `go mod tidy` check. The minimum Go version is 1.26.0.

### Documentation

- The package documentation of `backend` states who may modify what; that of `backendtest` lists what the suite cannot detect.
- `testdata/schema/README.md` states the origin and terms of the schema files.
