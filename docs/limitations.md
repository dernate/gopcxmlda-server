# Limitations and deviations

What the server deliberately does differently from what one might expect, and what it does not do. Page
numbers refer to the [specification](OPCDataAccessXMLSpecification.pdf), OPC XML-DA 1.0.

The library has not been run against a compliance test suite of the OPC Foundation (§2.9, p.26), and nothing
here is a claim of compliance. Which clients it is tested with is in [interoperability](interoperability.md).

## Deviations

### Every SOAP fault has HTTP status 500

The HTTP binding of SOAP 1.2 (Part 2, §7.5.2.2, not part of the OPC specification) gives a `Sender` fault the
status 400. The server sends 500 for it as well. Microsoft's .NET SOAP stack reports a 400 as
"(400) Bad Request" without the fault, so that the OPC code would be lost. The fault itself is as SOAP 1.2
prescribes: `Code/Value` is `Sender` or `Receiver` and the OPC code is in the `Subcode`. **What to do:** read
the fault in the body of a 500 response.

### A nil value is sent by leaving out `Value`

The text asks for an empty value element of type `xsi:nil`, for write-only items and for items without a
value (§3.3.2 p.49, §3.4.1 p.52, §3.5.2 p.60). The schema of Appendix B does not allow a nil `Value`, but
makes it optional, and the server follows the schema. Inside an array of `anyType` a nil element has
`xsi:nil="true"`. A nil value written by a client is accepted. **What to do:** a client takes a missing
`Value` for "no value", and looks at the quality and `ResultID` for the reason.

### Some literals that XML Schema does not have are accepted

`boolean` is also accepted as `true` or `false` in any letter case (`True`), not as `T` or `F`. `float` and
`double` also accept `nan`, `inf` and `infinity` in any letter case, the infinities with an optional sign.
Client libraries write these. The server itself always sends `true`, `false`, `NaN`, `INF` and `-INF`.
Every other value of a request has to be a literal of its type, or its item is `E_BADTYPE` and nothing is
written.

### A missing `ReturnValuesOnReply` is accepted

The schema requires the attribute on `Write` and `Subscribe` (§3.4.1 p.51, §3.5.1 p.56). If it is missing,
it counts as `false`. For a `Subscribe`, the first values then come with the first
`SubscriptionPolledRefresh`.

### `E_OUTOFMEMORY` also for one item, and for overload

The operation tables list it for faults (for example §3.6.2, p.65). The server also uses it as the result
code of an item, as §2.6 (p.21) does in an example: for a value that no reply has room for
(`MaxResponseBytes`), and for values it did not look at because others that cannot be sent took too much
work. A request refused because too many are in flight also gets `E_OUTOFMEMORY`, not `E_BUSY`, which means
a concurrent refresh of the same subscription (§3.1.9, p.37). **What to do:** repeat later; raise the limit
(see [server configuration](server-configuration.md)).

A value within a few hundred bytes of `MaxResponseBytes` (more with long error texts or other items in the
reply) can get the code although it would just have fitted. Very long result codes that together approach the
limit can cause the code or a fault without need.

### A far `HoldTime` is shortened

A `HoldTime` further ahead than `MaxPolledRefreshWait` (120 s) is shortened to it instead of being refused
with `E_INVALIDHOLDTIME`. **What to do:** set `StrictHoldTime` if the client is rather to be refused.

### Locale fallback within a language

A request for `de-AT` to a server that lists `de-DE` is answered in `de-DE`, and `RevisedLocaleID` says so.
Without a match the default locale is used (§2.4, p.11).

## Values and types

- **Conversions for `ReqType`** (§3.1.3, p.29) exist among numbers, booleans and strings, and between strings
  and `dateTime`, `time`, `date` and `duration`; `go doc ./xmlda Value.ConvertTo` lists them. Arrays, qualities, binary data and
  vendor types are not converted. Strings are the same for every locale, with a point as decimal separator
  (§3.4.1, p.53, makes localized conversion optional). A number becomes its shortest decimal form, and
  rounding to an integer goes to the nearest, ties to even. A time or date without a timezone stays without.
- **`dateTime` values are sent in UTC with milliseconds.** The offset a value was written with, and finer
  fractions, are not kept.
- **A `time` or `date` without a timezone** is sent as a `dateTime` without one (§2.7.1, p.24). Some clients
  reject the whole reply then. **What to do:** give such values a timezone if they are read by such a client.
- **Built-in XML Schema types** that are not part of OPC XML-DA are passed through if their content is a valid
  literal, except `ID`, `IDREF`, `IDREFS`, `ENTITY`, `ENTITIES` and `NOTATION`, which are refused, since
  their validity depends on a whole document. Names that XML Schema or OPC XML-DA do not define are
  `E_BADTYPE` when written.
- **The content of an `xsd:anyType` value is not checked** beyond being well-formed. A client that writes
  invalid content to an item that stores it can make later replies invalid against the schema.
- **Vendor types cannot be constructed by a backend.** A value of a vendor type that a client wrote can be
  kept and returned, but a backend cannot make one with content, change it, or restore it after a restart.
  This is planned for after the first public beta.
- **`xml.Unmarshal` into an `xmlda.Value` does not work**: it yields no value and no error, and `xml.Marshal`
  writes an empty element. Only the server reads and writes the message form.
- **Writing a quality or a timestamp without a value** is `E_NOTSUPPORTED` (§3.4.1, p.52).

## Result codes and names

- A success code that a reply cannot carry (a name XML does not allow, or a namespace that is no URI or
  contains `}` or U+FFFD) is left out; value and quality stay. Such an error code becomes `E_FAIL`. Property
  names with such a namespace are left out, and a value with one is `E_FAIL`.
- `S_UNSUPPORTEDRATE` in a `SubscribeResponse` and `S_DATAQUEUEOVERFLOW` in a refresh replace a success code
  of the backend on that item. The replaced code is delivered when the value or the code changes, or with
  `ReturnAllItems`.

## Subscriptions

- Subscriptions live in memory. A restart ends them, and they are not shared between instances.
- **The `ServerSubHandle` is a secret**: whoever knows it can refresh and cancel the subscription. It is
  random. Use TLS where others can read the traffic.
- **A deadband needs `highEU` and `lowEU`** from the backend. For an item without both, every change is
  reported (§3.5.1, p.57).
- **The revised sampling rate is as good as the backend's answer.** Without a `SamplingRateReviser` the
  server promises what the client asked for, within its limits, even if the device is slower.
- In a `SubscribeResponse`, an item whose value the server did not look at, because the reply had no room,
  has no error. With `ReturnValuesOnReply="true"` it is listed with the quality
  `badWaitingForInitialData`; the value comes with the first refresh.

## Requests

- Attributes of requests have to be literals of their XML Schema types, with the exceptions above.
  Enumeration values with surrounding blanks (`BrowseFilter=" item "`) are refused.
- A request with a character reference to a code point XML forbids, or that redefines the reserved prefixes
  or namespaces `xml` and `xmlns`, is refused as a whole.
- A written value that declares a namespace prefix which is no XML name is `E_BADTYPE`.
- **Not every breach of XML namespace well-formedness is refused**, for example an unused `xmlns:p=""`. This
  is planned for after the first public beta.
- A `RequestDeadline` that passes while a request is processed gives the remaining items `E_TIMEDOUT` for
  `Read`, `Write` and `Subscribe`; a `SubscriptionPolledRefresh` only checks it on arrival (§3.1.6, p.34).

## Transport and operation

- **HTTP only**, with a SOAP envelope; `server.Server` speaks HTTP/1.1 only. SOAP 1.1 and 1.2 are understood,
  and the reply uses the version of the request. No WSDL is served.
- **A client that closes its sending side before it has the reply may get none, or `E_FAIL`.** `net/http`
  takes the end of the request stream for the end of the client and cancels the calls into the backend.
- **Calls of `Read`, `Write`, `Browse` and `GetProperties` that are given up have no limit.** They go on
  running if the backend ignores its context. **What to do:** honour the context, and bound access to the
  device in the backend.
- **`Browse` and `GetProperties` are optional**: without the interface the operation is a fault,
  `E_NOTSUPPORTED`. Without a `Writer` every write is `E_ACCESS_DENIED`.
- **Continuation points** do not survive a restart and are not valid at another instance. A client starts the
  browse again on `E_INVALIDCONTINUATIONPOINT`. They can be replayed within their lifetime.
- **No authentication of its own.** See [server configuration](server-configuration.md#tls-and-authentication).
- OPC Alarms and Events is not part of this library.
