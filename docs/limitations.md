# Limitations and deviations

What the server deliberately does differently from what one might expect, and what it does not do. Page
numbers refer to the [specification](OPCDataAccessXMLSpecification.pdf), OPC XML-DA 1.0.

The library has not been run against a compliance test suite of the OPC Foundation (§2.9, p.26), and nothing
here is a claim of compliance. Which clients it is tested with is in [interoperability](interoperability.md).

## Deviations

### Every SOAP fault has HTTP status 500

A fault that the request caused (`Code/Value` `Sender`) has status 500 too, not a status of the 4xx class.
The reason, a client stack that loses the content of a 400 response, is in
[ADR-016](architecture/decisions/016-fault-http-status.md). The fault itself is as SOAP 1.2
prescribes: `Code/Value` is `Sender` or `Receiver` and the OPC code is in the `Subcode`. **What to do:** read
the fault in the body of a 500 response.

### A request that cannot be read is a fault with a code of SOAP

Such a fault has no OPC result code. §2.6 (p.21) asks for the fault code to be set to a code of the
specification whenever possible, but none of them says that a request cannot be read. The operation tables
leave room for such faults: "Additional faults may occur due to protocol or parsing errors" (for example p.50
and p.74). It is so for:

- a body that is no well-formed XML, is empty, or nests elements deeper than `MaxElementDepth`;
- XML in which the server finds no operation: no SOAP envelope, no body, or an empty one;
- a document with a document type declaration or another markup declaration, and an envelope that holds
  something other than it may (see [requests](#requests));
- a request for a known operation that cannot be decoded, for example with a `RequestDeadline` that is no
  `dateTime`.

The code is `Client` in SOAP 1.1 and `Sender` in SOAP 1.2, without a `Subcode`. The text begins with
`malformed request:` or `invalid <Operation> request:` and says what is wrong. The HTTP status is 500. For the
SOAP version of the reply see [the rule](specification/error-mapping.md#faults-on-the-wire). An envelope of an
unknown namespace is a [`VersionMismatch`](#the-form-of-a-versionmismatch-fault) fault. A header block with
`mustUnderstand` that the server does not know is a `MustUnderstand` fault, also without an OPC code. **What
to do:** do not expect an OPC code in every fault; correct the request before sending it again.

Other refusals are different: an operation that does not exist is `E_NOTSUPPORTED`, a request over most other
limits is `E_OUTOFMEMORY`, and 400 (the body of the request cannot be received), 403, 405, 408 and 415 are
plain HTTP errors without a SOAP fault.

### The form of a `VersionMismatch` fault

An `Envelope` whose namespace is neither that of SOAP 1.1 nor that of SOAP 1.2 is answered with a
`VersionMismatch` fault, and nothing of it is processed. Such an envelope does not say which form the fault is
to have: it is that of SOAP 1.2 for `Content-Type: application/soap+xml`, and that of SOAP 1.1 otherwise. The
fault has no `Upgrade` header block. Why: SOAP 1.2 recommends the block and SOAP 1.1 does not know it; a peer
whose `Envelope` is of neither namespace is not helped by a header of SOAP 1.2, so the fault keeps to what
both versions define.

This departs from both versions of SOAP. SOAP 1.1 §4.1.2 says: "the application MUST respond with a SOAP
VersionMismatch faultcode message (see section 4.4) using the SOAP
"http://schemas.xmlsoap.org/soap/envelope/" namespace", so the SOAP 1.2 form is not what it asks for. SOAP 1.2
Part 1 §5.4.7 says: "When a SOAP node generates a fault with a Value of Code set to "env:VersionMismatch", it
SHOULD provide an Upgrade SOAP header block in the generated fault message."
([ADR-022](architecture/decisions/022-envelope-and-markup.md)). **What to do:** send the envelope in the
namespace of SOAP 1.1 or 1.2; a client does not get a list of the supported versions from the fault.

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
Every other value of a request has to be a literal of its type, or its item is `E_BADTYPE` and that item is
not written.

### A missing `ReturnValuesOnReply` is accepted

The schema requires the attribute on `Write` and `Subscribe` (§3.4.1 p.51, §3.5.1 p.56). If it is missing, it
counts as `false`, because clients leave it out. This departs from §2.6 (p.21), which says of a SOAP fault:
"This would occur, for instance, in response to a badly formatted request (e.g., missing required
attributes).". For a `Subscribe`, the first values then come with the first `SubscriptionPolledRefresh`.

A missing `ItemName`, which §3.1.4 (p.30) calls a required attribute, is not refused either, in departure from
the same sentence: the backend gets an empty name and answers for it. Why: the schema of Appendix B does not
require the attribute (`ReadRequestItem` p.85, `SubscribeRequestItem` p.90), and only the backend knows
whether an `ItemPath` alone names an item; if not, it answers with a result code of its own. An `ItemPath` or
`ReqType` that is present but blank on an item overrides the list's.

### `E_OUTOFMEMORY` also for one item, and for overload

The operation tables list it for faults (for example §3.6.2, p.66). The server also uses it as the result
code of an item, as §2.6 (p.21) does in an example. A value that no reply has room for (`MaxResponseBytes`)
is treated by operation:

- `SubscriptionPolledRefresh`: the item gets `E_OUTOFMEMORY`, once.
- `Read`, `Subscribe`, `Browse`, `GetProperties`: the whole request is a fault `E_OUTOFMEMORY`.
- `Write`: the items are written, and the reply leaves out all values. The items then have quality `bad` and
  no `ResultID`: an item without an `E_` code was written.

An item also gets the code if the server did not look at its value because values that cannot be sent had
already taken too much work, and if its `ClientItemHandle` is longer than `MaxIdentifierLength`. A request
refused because too many are in flight also gets `E_OUTOFMEMORY`, not `E_BUSY`, which means a concurrent
refresh of the same subscription (§3.1.9, p.37). Why: the code is in the fault list of every operation and is
what the server answers at most of its other limits (among the exceptions: nesting deeper than
`MaxElementDepth` is a fault without an OPC code, and an item name or path longer than `MaxIdentifierLength`
is `E_INVALIDITEMNAME` or `E_INVALIDITEMPATH`, and a longer `ReqType` is `E_BADTYPE`). Such refusals for
overload are in English (`ErrorText` is not asked); one given for lack of a request slot is in the SOAP
version of the media type, see [the rule](specification/error-mapping.md#faults-on-the-wire). **What to do:**
repeat later; raise the limit (see [server configuration](server-configuration.md)).

A value within a few hundred bytes of `MaxResponseBytes` (more with long error texts or other items in the
reply) can get the code although it would just have fitted. Very long result codes that together approach the
limit can cause the code or a fault without need.

### A far `HoldTime` is shortened

A `HoldTime` further ahead than `MaxPolledRefreshWait` (120 s) is shortened to it instead of being refused
with `E_INVALIDHOLDTIME`. `WaitTime` is shortened too, so that hold and wait together stay within the same
maximum, also with `StrictHoldTime`. A refresh without changes can therefore be answered sooner than p.14
says, and the client is not told: "the server will not respond to the client refresh request until the sum of
Holdtime and Waittime has elapsed". Why: a waiting refresh holds a request slot, for a time that the client
chooses; and a `HoldTime` is shortened rather than refused because a client that always asks for more than the
maximum would otherwise fail at every refresh. **What to do:** set `StrictHoldTime` if the client is rather to
be refused for its `HoldTime`.

### Locale fallback within a language

A request for `de-AT` to a server that lists `de-DE` is answered in `de-DE`, and `RevisedLocaleID` says so.
Without a match the default locale is used, while §2.4 (p.11) asks for the default one already if the server
does not support `de` itself. Why: another country of the same language is closer to what was asked for than
the default. **What to do:** list `de` too, or name a supported locale exactly. If a client asks for another
locale and gets the invariant one, the reply has `RevisedLocaleID=""`. A backend that returns no
`SupportedLocaleIDs` is only logged, and the `GetStatus` reply then has no such element, although at least one
is asked for (§3.2.2, p.45).

### Pushed values are not thinned

With a `ChangeNotifier` the server does not thin events out to the sampling rate: with `EnableBuffering`, four
changes within milliseconds are all delivered for an item whose rate is 60 s. §2.5.3 (p.16) says: "the client
should only expect values at the negotiated SamplingRate." Why: the sampling rate says how often the server
looks at an item that it polls; of a backend that reports changes itself the server has no samples to space,
and dropping reported changes would lose values that a client asked to have buffered. **What to do:** a backend
that wants fewer values reports fewer; `WatchRequest` carries the rate. Their order is another matter, see
[pushed values in order of time](#pushed-values-are-put-in-order-of-time-at-a-price).

### The revised rate of a list is the fastest rate granted

`RevisedSamplingRate` of the list is the shortest rate that the server granted to an item of the request, or
the requested list rate if that is longer. §2.5.3 (p.17) asks for "Minimum (Fastest Supported Item Sampling
Rates)": "If RqtSR-List > Minimum (Fastest Supported Item Sampling Rates) Then RevisedSamplingRate-List =
RqtSR-List Else RevisedSamplingRate-List = Minimum (Fastest Supported Item Sampling Rates)". The two can
differ when an item asks for a rate of its own: for a list of 50 ms with items that ask for 5 s and 7 s the
reply says 5 s, although the items could be sampled faster. Why: the server knows what rate each item got, not
how fast it could be sampled; p.15 calls the rate "an indication of the fastest that a client should be
submitting SubscriptionPolledRefresh requests", and nothing changes for the client faster than the fastest
rate granted. **What to do:** take the rate as how often a refresh can have something new; for what an item
supports, ask for it with a shorter rate.

### A full shared buffer does not discard the oldest values

`MaxTotalBufferedSamples` (1,000,000) bounds the buffered changes of all items together. While it is used up,
an item that changes keeps only its latest changed value: its own older values are discarded, and those of
other items stay, even if they are older. In the example of §2.5.4 (p.18), where one buffer of six values
serves all items, "The Server would flush (1), (2), and (4)", that is the oldest ones; the rule there is: "If
the server determines that its maximum buffer capacity has been reached, then it will push out the older data,
keeping the newest data in the buffer." Why: the limit bounds the memory of all subscriptions together, a
limit of which the specification does not speak; an item that changes while it is used up gives up its own
history, so that its changes keep being delivered and the latest value of every item is kept. The loss is
reported with `DataBufferOverflow` and `S_DATAQUEUEOVERFLOW`. The limit of one item,
`MaxBufferedSamplesPerItem`, does discard the oldest. **What to do:** refresh often enough, or raise the limit
(see [server configuration](server-configuration.md)).

### A `ServerSubHandle` is not bound to a client

Every `Subscribe` gets a handle of its own, 128 random bits, but whoever knows it can refresh and cancel the
subscription, from any address and as any user. §3.5.2 (p.59) says: "ServerSubHandle is specific to the client
making the request." The protocol has no identity of a client that the server could bind it to.
**What to do:** treat the handle as a secret and use TLS; where clients must be kept apart, check in front of
the handler who uses which handle.

### A ping rate above the maximum is shortened

A `SubscriptionPingRate` longer than `MaxSubscriptionPingRate` (24 h) is shortened to it, and the reply does
not say so. The subscription can then be removed earlier than the client expects. §2.5 (p.14) lets a server
end it only "after the period specified by SubscriptionPingRate has elapsed since the last response"; p.57
says that the server "may reevaluate the existence of the client at a rate faster than the
SubscriptionPingRate based on its own implementation, and resource constraints", and the server relies on that
([OQ-38](specification/open-questions.md#oq-38-may-a-server-shorten-a-subscriptionpingrate)). On the strength
of p.57 the [traceability matrix](specification/traceability-matrix.md) counts this as implemented. Why: the
client chooses the rate, and until the time has passed a client that is gone for good holds its share of
`MaxConcurrentSubscriptions` and has its items polled. **What to do:** refresh at least once within the
maximum, or raise it.

### The server state in a reply can be up to `StatusCacheTTL` old

For operations other than `GetStatus` the server uses the result of one `GetStatus` of the backend for
`StatusCacheTTL` (250 ms). `ServerState` in such a reply, and whether the operation is refused because of the
state, can be that old, while §3.1.8 (ReplyBase, p.36) says that `ServerState` communicates the current state.
Why: without the cache every request costs one more `GetStatus` call of the backend, which doubles the load on
a device and adds its latency to the request. **What to do:** set a negative `StatusCacheTTL` where this
matters; every request then calls `GetStatus`.

### A property name without a namespace is taken for a standard one

In `PropertyNames`, `accessRights` without a namespace is read as the standard property of that name, although
"QNames are equal only if the name and the namespace are equal" (§2.7.1, p.24). Why: no vendor may use such a
name (§3.1.10, p.39), and toolkits that put a prefix on every element send it without one, as the
`PropertyNames` of the specification's own example do (p.77). **What to do:** name a vendor's property with
its namespace.

### Error texts are English unless the application translates them

`RevisedLocaleID` names the locale chosen from the backend's `SupportedLocaleIDs`, but the server's own error
texts exist in English only: a `Read` with `LocaleID="de-AT"` can be answered with `RevisedLocaleID="de-DE"`
and an English text. Why: the library cannot know which languages an application needs. An application
supplies the text of a result code, in the reply's `Errors` and in faults, with `Config.ErrorText`; not
replaced are the fixed texts of refusals for overload, faults without an OPC code, and the English detail that
some faults carry behind the text of their code. §2.4 (p.11) says that "localized strings will be returned in
the language specified by the value of the RevisedLocaleID". **What to do:** set `Config.ErrorText` for every
locale that the backend lists.

### An item is not always told its sampling rate

With `ReturnValuesOnReply="false"` an item without a result code is not listed in the `SubscribeResponse`,
because §3.5.2 (p.60) says: "If ReturnValuesOnReply is “false” and no errors are found, RItemList will be
empty." If neither it nor the list asked for a rate, or it asked for 0, the reply does not say which rate it
got: the list's `RevisedSamplingRate` is the shortest of all items, or the requested list rate if that is
longer. **What to do:** ask for a rate, or subscribe with `ReturnValuesOnReply="true"`.

## Values and types

- **Conversions for `ReqType`** (§3.1.3, p.29) exist among numbers, booleans and strings, and between strings
  and `dateTime`, `time`, `date` and `duration`; `go doc ./xmlda Value.ConvertTo` lists them. Arrays,
  qualities, binary data and vendor types are not converted. Why: the specification does not define the
  conversions itself, it refers to the OPC DA Custom Specification for them (p.29), which was not available
  for this implementation, so the library converts only between scalar types where the result is unambiguous.
  Strings are the same for every locale, with a point as decimal separator (§3.4.1, p.53, makes localized
  conversion optional). A number becomes its shortest decimal form, and rounding to an integer goes to the
  nearest, ties to even. A time or date without a timezone stays without.
- **A `dateTime` value is sent in UTC with milliseconds.** The offset it was written with, and finer
  fractions, are not kept. A `date` or `time` value, which is sent as a `dateTime`, keeps its own timezone.
- **Years** of a `dateTime` or `date` are read with four digits only: a negative year or one above 9999 is
  refused from a client (`E_BADTYPE` for a value). A backend's value above 9999 is sent; one before the year
  1 is `E_FAIL`.
- **A `Write` with `ReturnValuesOnReply`** returns the value in the type that was written, if the server can
  convert it. Otherwise it is sent in the type the backend has, although §3.4.2 (p.54) says: "The data type of
  the returned value(s) shall match the data type of the value(s) being supplied in the Write request."
  **Arrays are never converted to the written type**, also where their elements could be, for the reason given
  for `ReqType` (p.54 asks for the written type and p.53 for an attempt to convert, neither says which
  conversions there are): for a written `ArrayOfInt` an `ArrayOfDouble` of the backend is returned as it is.
  **What to do:** return the item's value in the written type from the `Writer` (`WriteOutcome`), or let the
  client accept the item's type.
- **Enumerations have one representation.** The server does not map between the strings and the integers of an
  enumeration by the requested type (§2.7.2, p.24); the backend returns one of them. Why: which number stands
  for which name is application data that the backend has.
- **A `time` or `date` without a timezone** is sent as a `dateTime` without one (§2.7.1, p.24). **What to
  do:** give such values a timezone if a client needs one.
- **Built-in XML Schema types** that are not part of OPC XML-DA are passed through if their content is a valid
  literal, except `ID`, `IDREF`, `IDREFS`, `ENTITY`, `ENTITIES` and `NOTATION`, which are refused, since
  their validity depends on a whole document. Names that XML Schema or OPC XML-DA do not define are
  `E_BADTYPE` when written.
- **The content of an `xsd:anyType` value is not checked** beyond being well-formed. A client that writes
  invalid content to an item that stores it can make later replies invalid against the schema.
- **Vendor types cannot be constructed by a backend.** A value of a vendor type that a client wrote can be
  kept and returned, but a backend cannot make one with content, change it, or restore it after a restart.
  Why: a constructor would have to check the content that the backend supplies, so that no reply can become
  ill-formed XML; that check is planned for after the first public beta.
- **A `Value` cannot be decoded** from XML or JSON: `xml.Unmarshal` returns the error of
  `Value.UnmarshalText`, and `json.Unmarshal` returns it for a string and an error of its own for every other
  value but `null`, which changes nothing; a field tagged `,innerxml` stays empty without an error. A struct
  that embeds a `Value` cannot be decoded as a whole; give the `Value` a field name. `xml.Marshal` of a
  `Value` writes an empty element and `json.Marshal` `{}`, without an error. Why: only the server reads and
  writes the message form, and the method is there so that decoding does not end in an empty value unnoticed.
  `xml.Unmarshal` into an `xmlda.OPCQuality` returns no error and reads nothing into it: a new one stays a
  good quality.
- **Writing a quality or a timestamp without a value** is `E_NOTSUPPORTED` (§3.4.1, p.52).
- **The server passes a written value on whatever the quality.** That the value of a write is ignored if the
  quality is not good (§3.4.1, p.52), and that an item takes a quality and a timestamp both or neither, is up
  to the backend, by [its contract](backend-implementation.md#writing)
  ([ADR-023](architecture/decisions/023-writing-qualifiers.md)). The server still refuses a value that
  is no literal of its type (`E_BADTYPE`, a number out of range `E_RANGE`), also next to such a quality. What the conformance kit cannot detect
  of this is in `go doc ./backend/backendtest`.

## Result codes and names

- A success code that a reply cannot carry (a name XML does not allow, or a namespace that is no URI or
  contains `}` or U+FFFD) is left out; value and quality stay. Such an error code becomes `E_FAIL`. Property
  names with such a namespace are left out, and a value with one is `E_FAIL`.
- `S_UNSUPPORTEDRATE` in a `SubscribeResponse` and `S_DATAQUEUEOVERFLOW` in a refresh replace a success code
  of the backend on that item. The replaced code is delivered when the value or the code changes, or with
  `ReturnAllItems`.

## Subscriptions

- Subscriptions live in memory. A restart ends them, and they are not shared between instances.
- **The `ServerSubHandle` is a secret**: whoever knows it can refresh and cancel the subscription, see
  [above](#a-serversubhandle-is-not-bound-to-a-client).
- **A deadband needs `highEU` and `lowEU`** from the backend. For an item without both, every change is
  reported (§3.5.1, p.57). Why: a deadband "Specifies the percentage of full engineering unit range of an
  item’s value that must change prior to being returned in a SubscriptionPolledRefresh response"; without the
  range there is nothing to take a percentage of, and a guessed range would hide changes.
- **The revised sampling rate is as good as the backend's answer.** Without a `SamplingRateReviser` the server
  promises what the client asked for, within its limits, even if the device is slower. Why: only the backend
  knows which rates a device supports.
- In a `SubscribeResponse`, an item whose value the server did not look at, because values that cannot be
  sent had taken too much work, has no error. With `ReturnValuesOnReply="true"` it is listed with the quality
  `badWaitingForInitialData`; the value comes with the first refresh.

### Pushed values are put in order of time, at a price

"The server is required to return values for any particular item in chronological order" (§2.5.4, p.18). The
server therefore delivers the values of an item in the order of their timestamps, whatever order a
`ChangeNotifier` reports them in. Equal timestamps keep the order of arrival, and an event without a timestamp
counts as being as late as the latest one known of the item. A change that arrives late takes its place among
the changes that are not yet collected.

A change is dropped, and the client never gets it, if it is older than a value of the item that the server has
already put into a reply, or than the value read at the `Subscribe`, which counts also if no reply carried it
(`ReturnValuesOnReply="false"`). This is so also if the reply was lost. After the server has set the time of
an item back (below), the read that did so counts in the same way. `DataBufferOverflow` is not set for a
dropped change. The log has a warning, `subscription: a pushed event was dropped, it is older than what can
still be delivered for the item`, whose `behind` says how far; the first drop of an item is logged at once,
later ones are counted and reported at most once an hour, and only ten items at a time have lines of their
own.

A client gets an earlier timestamp after a later one in two cases. A refresh with `ReturnAllItems` gives an
unchanged value of a watched item the present time, and a change that arrives later can carry an earlier one.
And a read of the server's own can show that an item's time has gone back: that value is delivered with its
older timestamp, and the order starts again from there. A read of a polled item is always delivered as read;
an older read of a watched item only if it follows a late event and is not older than that event. The time of
a watched item goes back, with a warning in the log, so that it does not stay silent until its clock has caught up.

Why the exceptions: p.18 asks both for this order and that "the values which are returned will always return
at least the current value for a changed item"; when a device's clock is set back the two cannot both be kept,
and the server then delivers the current value with its earlier time; the `ReturnAllItems` case follows from
p.19.

After an event that is older than what the server knows of its item, the server reads that item, one sampling
period of the item later, unless an event of it that is not late comes first. A backend whose events come in
order is not read for this. While such reads are followed by late events again, the next one waits 2, 4, 8 and
so on sampling periods, up to a minute (or one sampling period, if that is longer); only an event in order
ends this, not time without events. An `E_` condition of an item ends with the next event that reports no
failure, however old that is. The client ends with the present value of the item, provided that the backend
keeps its duties: the server's read comes at the latest one minute after the late event, or one sampling
period of the item if that is longer; the time of the `Read`, and its repeats after a failure, come on top.

What this costs, with a backend that keeps its duties (below). The figures are measurements of single scenarios
in simulated time, not guarantees; "refresh" is how often the client asks.

- **Events that overtake each other are lost** if a refresh has meanwhile taken a newer value: with delays of
  up to a second and a client that asks ten times a second, more than half of the changes can be lost this
  way. An item that changed ten times a second, sampled at 1 s, with each event delayed by a random time of up
  to 1 s: of 600 changes, 283 arrived with a refresh every 0.1 s, 490 with one every second; of 6000, 2742 and
  4866. With delays of up to 5 s it was 114 of 600 with a refresh every 0.1 s and 168 with one every second.
  With delays of up to 100 ms, too short to overtake, all arrived. The client ended with the present value in
  each run.
- **After a lost reply**, late events older than the newest value in it are gone, although the client never saw
  that value. Only the log says so.
- **Slow delivery.** After a late event of its own, an item whose events are under way for a long time can lose a
  few changes until the waits between the reads are longer than that time: with a change every 2 s for 10
  minutes, 281 of 300 arrived with events 20 s under way, and 251 with 50 s.
- **More reads.** A late event can cost a `Read` of its item. With 100 items and one late event every 10 s, a
  correct backend got 360 reads in an hour; with one every second 3601, at sampling rates of 0.1 s and 1 s.
  Without late events it got 2.
- **A device clock set back**, or one timestamp far in the future: changes are missing for about a sampling
  period, and the next value has an older timestamp than the one before it.
- **A client's `Write` with an old `Timestamp`** that the backend takes over makes the event late; the value
  arrives with the read about a sampling period later, with that old `Timestamp`.

**The backend's duty.** `Read` and the events of an item take their timestamps from the same clock, with the
same resolution, and a `Read` is never behind events already sent, as one from a cache that has not caught up
would be; after a late event such a `Read` can leave the client with an old value for good. The order in which
events are sent is no duty. If the clock of the events is behind that of `Read`, changes are dropped, and a
client can see an older value again before it gets the present one. An item that changed ten times a second
for ten minutes, sampled and refreshed every second, delivered of 6000 changes:

| Events behind `Read` by | 0.5 s | 3 s | 10 s | 30 s | 55 s | 65 s or 1 h |
|---|---|---|---|---|---|---|
| Changes delivered | 5997 | 5941 | 5753 | 5394 | 4825 | 15 |

The client's value can then be up to a minute old, or a sampling period if that is longer, and the time of a
read on top. A lag of less than a minute is caught up with after about two to three times that lag, if the
item keeps changing. Further behind, an item that keeps changing gives about one value a minute, or one a
sampling period if that is longer; one that changes rarely can lose nothing.

A short burst arrives thinned while the clock is behind. An item sampled at 0.5 s and refreshed every second,
60 changes within 6 s: 32 arrived with events 1.5 s behind and 4 with events a minute behind; at a sampling
rate of 10 s it was 46 and 1. The client still ends with the present value, and time without events does not
end the waits between the reads. **What to do:** keep the duty; `backendtest` finds part of the breaches
([backend guide](backend-implementation.md)). Watch the log for the warnings above.

## Requests

- Attributes of requests have to be literals of their XML Schema types, with the exceptions above.
  Enumeration values with surrounding blanks (`BrowseFilter=" item "`) are refused.
- A request with a character reference to a code point XML forbids, or that redefines the reserved prefixes
  or namespaces `xml` and `xmlns`, is refused as a whole.
- In content that is kept as XML (a value of a vendor type, the content of an `anyType` value), a declaration
  of a namespace prefix which is no XML name makes the written value `E_BADTYPE`. Elsewhere such a declaration
  is not refused.
- **A request whose encoding is in any doubt is refused**, see [the encoding of a request](#the-encoding-of-a-request).
- **A document type declaration (DOCTYPE) is refused**, as is any other `<!` construct that is no comment and
  no CDATA section, wherever it stands, inside a value too. The whole request is a fault and the backend is not
  called (SOAP 1.1 §3; SOAP 1.2 Part 1 §5).
- **Processing instructions are accepted and ignored**, since the server takes nothing from them and a
  conforming client sends none. SOAP 1.1 §3 and SOAP 1.2 Part 1 §5 say that a message must not contain them;
  SOAP 1.2 says in addition that a receiver should answer one with a fault, which the server does not do. An
  XML declaration anywhere but at the start is refused.
- **`Header` and `Body` are those in the namespace of the `Envelope`.** A request without such a `Body` is
  refused. Another element beside them is refused anywhere in SOAP 1.2; in SOAP 1.1 it is refused before the
  `Body`, and after it, where SOAP 1.1 allows further elements, it is not read, its `mustUnderstand` included.
- **An `Envelope` without a namespace is read as SOAP 1.1**, a tolerance that is kept although none of the
  tested clients is known to need it. Its
  `Header` and `Body` have none either, and for elements beside them the rule of SOAP 1.1 holds.
- Not enforced: that elements after the `Body` of a SOAP 1.1 envelope are namespace-qualified, and the order
  of `Header` and `Body`.
- **Not every breach of XML namespace well-formedness is refused**, for example an unused `xmlns:p=""`. Why:
  Go's `encoding/xml`, which reads the requests, does not report them. The server checks some itself, such as
  a redefined prefix `xml` and two attributes of one expanded name; the rest is planned for after the first
  public beta. Outside the root element, an empty or blank CDATA section, a character reference to white
  space, and white space that XML does not know as such (U+0085, U+00A0, U+3000 and others) are not refused
  either: the request is processed, because `encoding/xml` reports each as blank character data.
- A `RequestDeadline` that passes while a request is processed gives the remaining items `E_TIMEDOUT` for
  `Read`, `Write` and `Subscribe` (§3.1.6, p.34); a `SubscriptionPolledRefresh` only checks it on arrival
  (§3.6.1, p.62).

### The encoding of a request

A request may be in UTF-8, UTF-16, ISO-8859-1, Windows-1252 or US-ASCII. Three things can name the encoding:

- a byte-order mark, and for UTF-16 also the first bytes;
- the `charset` of the `Content-Type`;
- the XML declaration.

The server processes a request only if every name is in the table below and the request, read in each encoding
named, is the same text. It does not choose between them. If nothing names an encoding, it is UTF-8. So a
request with `charset=utf-8` and `encoding="ISO-8859-1"` passes while it is ASCII and is refused otherwise.

| Encoding | Names, compared without regard to case |
| --- | --- |
| UTF-8 | `utf-8`, `utf8`, `csUTF8` |
| US-ASCII | `us-ascii`, `ascii`, `ANSI_X3.4-1968`, `ANSI_X3.4-1986`, `ISO_646.irv:1991` †, `ISO646-US`, `iso-ir-6`, `us`, `IBM367`, `cp367`, `csASCII` |
| ISO-8859-1 | `ISO-8859-1`, `ISO_8859-1`, `ISO_8859-1:1987` †, `latin1`, `l1`, `iso-ir-100`, `IBM819`, `CP819`, `csISOLatin1` |
| Windows-1252 | `windows-1252`, `cp1252`, `csWindows1252` |
| UTF-16 | `UTF-16`, `csUTF16`; with the byte order: `UTF-16BE`, `csUTF16BE`, `UTF-16LE`, `csUTF16LE` |

`ISO_646.irv:1991` and `ISO_8859-1:1987`, marked † in the table, work as `charset` only: an XML declaration
cannot carry them, since the grammar of XML 1.0 has no `:` in an encoding name, and such a declaration is
refused.

Any other name is refused, also a near one such as `iso88591` or `utf_8`, and so is an empty `charset`. A
UTF-16 name needs a request that is UTF-16 by its first bytes.

Bytes that are not legal in a named encoding are refused (XML 1.0 §4.3.3), wherever they stand, comments and
processing instructions included: invalid UTF-8; in UTF-16 an unpaired or misordered surrogate or an odd
number of bytes; in US-ASCII a byte above 0x7F. Every byte is accepted in ISO-8859-1, and in Windows-1252 too:
the five bytes it does not assign (0x81, 0x8D, 0x8F, 0x90, 0x9D) are read as the control characters of the
same value.

The XML declaration is read by the grammar of XML 1.0: white space around `=`, either kind of quote, version
1.0 only, at most 1024 bytes. What begins as a declaration and does not match is refused.

Of the `Content-Type`:

- It is at most 1024 bytes, and several `Content-Type` header lines must be identical.
- A parameter in the extended form of RFC 2231 (`charset*`, `charset*0`, ...) is refused.
- A header that is not valid MIME, such as one with an unquoted `action=urn:a`, is read if it is
  `type/subtype` followed by `;name=value` parameters. One that cannot be read either way is refused if it
  contains the word "charset", and is otherwise judged by its media type.
- Empty parameters, as in `text/xml; charset=utf-8;;` or with a trailing `;`, are allowed (RFC 9110 §5.6.6).

Every such refusal is a `Client` (SOAP 1.2: `Sender`) fault with HTTP status 500 and a text beginning with
`malformed request:` ([texts](specification/error-mapping.md#faults-on-the-wire)); the backend is not called.

For the SOAP version of the fault see [the rule](specification/error-mapping.md#faults-on-the-wire).

**What to do:** send UTF-8, say so or say nothing, and quote parameter values that contain `:`.

## Transport and operation

- **HTTP only**, with a SOAP envelope; `server.Server` speaks HTTP/1.1 only. SOAP 1.1 and 1.2 are understood,
  and the reply to a request that the server processes uses its version; for other faults see [the
  rule](specification/error-mapping.md#faults-on-the-wire). No WSDL is served.
- **A client that closes its sending side before it has the reply may get none, or `E_FAIL`.** `net/http`
  takes the end of the request stream for the end of the client and cancels the calls into the backend.
- **Calls of `Read`, `Write`, `Browse`, `GetProperties` and of the `GetStatus` operation that a backend
  ignoring its context leaves behind have no limit** without `MaxConcurrentBackendCalls`. The server cancels
  the context of a call it gives up; a backend that honours it leaves nothing behind. The same holds for the
  `GetStatus` of the state check. With `StatusCacheTTL` not negative and `BackendTimeout` positive, requests
  leave behind one more such call for each `BackendTimeout` while `GetStatus` ignores its context and does not
  return; with a negative `BackendTimeout` there is never more than one. With a negative `StatusCacheTTL`
  every request calls `GetStatus` itself and can leave its own call behind ([server
  configuration](server-configuration.md#device-load)). With it such calls hold its slots until they return,
  and nothing further is called while all are held. **What to do:** honour the context; set
  `MaxConcurrentBackendCalls` or bound access to the device in the backend.
- **A small `MaxConcurrentBackendCalls` makes calls queue.** Calls get their slot in the order of coming; a
  client's request has no priority over polls. One slow call delays every other, and an item that does not
  answer does so at every poll ([server
  configuration](server-configuration.md#one-bound-for-all-backend-calls) says which settings to lower). A
  device too slow for the subscribed rates is polled more slowly than `RevisedSamplingRate` says, and clients
  are not told. What a `Subscribe` did without for lack of a slot (engineering unit ranges, revised rates, the
  watch) is not made up for later.
- **The engineering unit ranges for a `Deadband` have 2 s**, a fixed limit, or a quarter of the time the
  request has left if that is less, the wait for a slot included; `BackendTimeout` bounds them too if it is
  less. If they are not there in time, the deadbands of that `Subscribe` are ignored for as long as the
  subscription exists; the log says so, the client is not told. With many polls ahead in the queue this is the
  first to run out.
- **`Browse` and `GetProperties` are optional**: without the interface the operation is a fault,
  `E_NOTSUPPORTED`. Without a `Writer` every write is `E_ACCESS_DENIED`. Why: a data source need not have an
  address space to browse or properties to report, and the code lets a client tell.
- **Continuation points** do not survive a restart and are not valid at another instance. A client starts the
  browse again on `E_INVALIDCONTINUATIONPOINT`. They can be replayed within their lifetime.
- **No authentication of its own.** Why: the specification leaves security to the transport: "The assumption
  that OPC XML-DA makes is that the transport will handle security, e.g., HTTPS" (§2.8, p.25). The handler is
  an `http.Handler`, which an application wraps with its own TLS and authentication, see [server
  configuration](server-configuration.md#tls-and-authentication).
- OPC Alarms and Events is not part of this library.

## Testing and tools

- **Replies of the container tests are not validated** against the schema; those of the other tests are
  ([interoperability](interoperability.md#running-the-tests)).
- **Clients.** Which are tested, and that no .NET client is among them, is in
  [interoperability](interoperability.md#tested-clients), with the few things the server does for a client's sake.
- **The conformance kit writes to the backend** and cannot detect every breach of the contract
  ([implementing a backend](backend-implementation.md#the-conformance-kit)).
