# Open questions

Places where the specification is ambiguous, silent or contradicts itself, with the reading the server
follows. The first part lists what the specification itself leaves open: another implementation can read it
differently. The second part lists questions of implementation that are decided. The numbers are stable and
appear in code comments; gaps in the numbering are intentional. Deviations are in
[limitations](../limitations.md).

## Readings of the specification

### OQ-1: `E_BADTYPE` and `E_INVALIDITEMID` are not in the table of codes

§3.1.9 (pp. 37-38) lists the standard codes without them, but operations use them (§3.4 pp. 54-55 and
others). **Reading:** both are standard codes in the XML-DA namespace.

### OQ-2: No code is named for an unknown operation

The definition of `E_NOTSUPPORTED` (p. 38) is about writing quality and timestamp. **Reading:** an unknown
operation is answered with a fault with `E_NOTSUPPORTED`, the closest standard code. So are `Browse` and
`GetProperties` of a backend without them. The specification says nothing about a request for an unknown
operation (p. 38 defines only the code), so answering it with this fault is a decision of this server, not a
requirement.

### OQ-9: Cancelling an unknown handle

`SubscriptionCancelResponse` has no place for an error, and no code is named for this case (§3.7, pp. 67-68).
**Reading:** cancelling an unknown or cancelled handle succeeds. A client can cancel twice, and a cancel can
cross the removal of an abandoned subscription.

### OQ-14: An empty value: `xsi:nil` in the text, not nillable in the schema

The text asks for an empty value element of type `xsi:nil` (§3.3.2 p. 49, §3.4.1 p. 52, §3.5.2 p. 60). The
schema of Appendix B does not declare `Value` nillable, so such a reply is invalid, and makes it optional.
**Reading:** the schema has precedence; the server leaves `Value` out, and accepts `xsi:nil` from a client.

### OQ-15: Missing required attributes

§2.6 (p. 21) names a missing required attribute as an example of a fault. Clients omit
`ReturnValuesOnReply`. **Reading:** the server tolerates it (it counts as `false`), and a missing `ItemName`
reaches the backend as an empty name. Both depart from the text and are in
[limitations](../limitations.md#a-missing-returnvaluesonreply-is-accepted).

### OQ-16: The first values after `ReturnValuesOnReply="false"`

The server must not deliver item values in the `SubscribeResponse` (§3.5.1, p. 57); the text there does not
say with which call the client gets the first ones. **Reading:** with the first `SubscriptionPolledRefresh`.

### OQ-17: What an item error in a `SubscribeResponse` means

A subscription consists of the valid items (§3.5.2, p. 60). **Reading:** an item with an error about the item
itself (unknown, access denied, `Deadband` out of range, a `ReqType` its type can never be converted to) is
not subscribed. `E_RANGE` for a `ReqType` conversion of the current value concerns that value only: the item
is subscribed. An item that is subscribed gets no error because its value was too large to look at; with
`ReturnValuesOnReply="true"` it is listed with the quality `badWaitingForInitialData`, and the value comes
with the first refresh.

### OQ-18: `E_BUSY` or `E_OUTOFMEMORY` for overload

`E_BUSY` is defined for a second polled refresh of a subscription (p. 37); no code is named for an overloaded
server. **Reading:** overload and most configured limits are `E_OUTOFMEMORY` (exceptions in
[limitations](../limitations.md#e_outofmemory-also-for-one-item-and-for-overload)); `E_BUSY` keeps its one
meaning.

### OQ-19: An unsupported locale

§2.4 (p. 11) says that the server should "select the best matching locale by ignoring the country component of
the locale. If the server does not support the country neutral locale for a specific language then the server
should select its default locale". §3.1.8 (p. 36) has a simpler rule: "the server will return its default
locale id in this attribute". **Decision:** the requested locale if supported, else one with the same
language, another country's included (`de-AT` gives `de-DE`), else the default. This departs from both
sentences where another country of the language is chosen, and is in
[limitations](../limitations.md#locale-fallback-within-a-language).

### OQ-20: HTTP status of a SOAP 1.2 fault

The specification is written for SOAP 1.1, whose HTTP binding has status 500 for every fault. The HTTP
binding of SOAP 1.2 has 400 for a `Sender` fault. **Reading:** 500 for every fault, because with 400 some
client libraries never show the fault to the application.

### OQ-21: A deadband without engineering unit range

The deadband is a percentage of the full range (§2.5.3, p. 17; §3.5.1, p. 57); the specification does not
say what applies to an item without one. **Reading:** every change is reported.

### OQ-22: A `HoldTime` that is too far ahead

`E_INVALIDHOLDTIME` means the time is too long, as the server determines (p. 37). **Reading:** by default the
server shortens the time to `MaxPolledRefreshWait`; with `StrictHoldTime` it refuses it. Shortening departs
from p. 14, which has the server wait until the sum of `HoldTime` and `WaitTime` has elapsed
([limitations](../limitations.md#a-far-holdtime-is-shortened)).

### OQ-23: `E_OUTOFMEMORY` for one item

§2.6 (p. 21) names `E_OUTOFMEMORY` as an example of the code of a critical error of an item, while the lists
of the operations have it only among the faults (for example §3.6.2, p. 66). **Reading:** it can be both;
where one value cannot be delivered, the server says so for that item and delivers the others.

### OQ-24: Which `ReqType` conversions exist

The specification refers to the OPC DA Custom Specification (§3.1.3, p. 29), which was not available.
**Reading:** the conversions of [type mapping](type-mapping.md#conversions-reqtype); where the result would
be doubtful, there is none.

### OQ-25: The date of a time sent as `dateTime`

`time` is transmitted as `dateTime` (§2.7.1, p. 24); no date is named. **Reading:** `1899-12-30`, the zero
date of VT_DATE.

### OQ-26: The type of a returned value that cannot be converted

The data type of a returned value "shall match" that of the written value (§3.4.2, p. 54); the specification
does not say what to send if the value read back cannot be converted to it. **Decision:** it is sent in its
own type. Arrays are never converted, so an array comes back in the item's type. This departs from the "shall"
and is in [limitations](../limitations.md#values-and-types).

### OQ-27: A `dateTime` without time zone

XML Schema allows it and the specification does not say what it means. **Reading:** UTC, the zone the server
sends its own times in.

### OQ-28: The fastest rate for data that arrives by exception

A requested rate of 0 is answered with 0 or with the fastest practical rate (§2.5.3, p. 17). **Reading:** the
server answers with `MinSamplingRate`, or with what `backend.SamplingRateReviser` returns.

### OQ-29: Which combinations of value, quality and timestamp a server may refuse

§3.4.1 (p. 52) has two sentences that pull apart: "The servers must either support writing none of these
qualifying attributes, or they must support writing all on a per item basis." and "If a client attempts to
write any value, quality, timestamp combination and the server does not support the requested combination
(which could be a single quantity such as just timestamp), then the server will not perform any write and will
return the E_NOTSUPPORTED error code." **Decision:** the first is read strictly: per item, a quality and a
timestamp are taken, each and both, or neither. It is the backend's part, and the conformance kit fails a
backend that takes one of them and answers the other `E_NOTSUPPORTED`; another code for the other it does not
judge ([ADR-023](../architecture/decisions/023-writing-qualifiers.md)).

### OQ-30: The order of pushed values

"The server is required to return values for any particular item in chronological order" (§2.5.4, p. 18).
The text does not say what becomes of a change that a backend reports after a newer one has been returned.

**Decision** (decided for the first public beta): the server delivers the values of an item in the order of
their timestamps, whatever order the backend reports them in. A pushed change that is older than a value of
the item already put into a reply, or than the value read at the `Subscribe`, is dropped without
`DataBufferOverflow`, and logged; after a late event the server reads the item. A client gets an earlier
timestamp after a later one in two cases. A refresh with `ReturnAllItems` gives an unchanged value of a
watched item the present time, and a change that arrives later can carry an earlier one. And a read of the
server's own can show that an item's time has gone back: that value is delivered with its older timestamp, and
the order starts again from there. A read of a polled item is always delivered as read; an older read of a
watched item only if it follows a late event and is not older than that event.

The costs: changes that overtake each other across a refresh are lost, as are late ones after a lost reply,
late events cause further reads, and a backend whose events are stamped behind its `Read` loses changes.
Figures are in [limitations](../limitations.md#pushed-values-are-put-in-order-of-time-at-a-price).

### OQ-31: The revised sampling rate of a list

The pseudo code of §2.5.3 (p. 17) has "RevisedSamplingRate-List = Minimum (Fastest Supported Item Sampling
Rates)", and p. 15 calls the rate "an indication of the fastest that a client should be submitting
SubscriptionPolledRefresh requests". **Decision** (decided for the first public beta: kept): the shortest rate
granted to an item, or the requested list rate if that is longer. This departs from the pseudo code and is in
[limitations](../limitations.md#the-revised-rate-of-a-list-is-the-fastest-rate-granted).

### OQ-32: What a full buffer that all items share discards

"If the server determines that its maximum buffer capacity has been reached, then it will push out the older
data, keeping the newest data in the buffer" (§2.5.4, p. 18), and in the example there, "If the buffer can
only hold 6, and the following items come in", "The Server would flush (1), (2), and (4)": the oldest values.
**Decision** (decided for the first public beta: kept): while the limit of all items is used up, the item that
changes keeps only its latest value, and other items keep theirs. This departs from the rule and the example
and is in [limitations](../limitations.md#a-full-shared-buffer-does-not-discard-the-oldest-values).

### OQ-33: Is `SubscriptionPingRate` required?

The text says "This is a required attribute" (§3.5.1, p. 57); the schema (p. 90) has it optional with the
default 0. **Reading:** the schema; a missing one counts as 0 (OQ-10).

### OQ-34: Is `WaitTime` required?

The schema of §3.6.1 (p. 62) has `use="required"`, Appendix B (p. 91) does not. **Reading:** optional; a
missing one is 0.

### OQ-35: Is `ReqType` of a `SubscribeRequestItem` required?

The schema of p. 56 has `use="required"`, Appendix B (p. 90) does not. **Reading:** optional.

### OQ-36: A change of exactly the deadband

"Uninteresting" changes are "those which are less than the Deadband" (§2.5.3, p. 17), while the deadband is
met in §3.5.1 (p. 57) when an element "exceeds" it. **Reading:** a change of exactly the deadband is reported.

### OQ-37: The order of the subscriptions in a refresh reply

§3.6 (p. 62) says that the server "will maintain the order of Items within each polled subscription list, and
for subscriptions in the response (relative to the ServerSubHandles)"; p. 65 says "There is no implied ordering
of the data returned based on the ServerSubHandles". **Reading:** the server keeps the order of the request; a
client should go by `SubscriptionHandle`.

### OQ-38: May a server shorten a `SubscriptionPingRate`?

"The server is free to terminate the subscription any time after the period specified by SubscriptionPingRate
has elapsed since the last response to a refresh service call" (§2.5, p. 14). The description of the attribute
says that the server "should attempt to honor the client’s request, but it may reevaluate the existence of the
client at a rate faster than the SubscriptionPingRate based on its own implementation, and resource
constraints" (§3.5.1, p. 57). **Reading:** the second permits a maximum: a longer ping rate is shortened to
`MaxSubscriptionPingRate`. The reply cannot say so
([limitations](../limitations.md#a-ping-rate-above-the-maximum-is-shortened)).

### OQ-39: What "`ServerSubHandle` is specific to the client" asks

"ServerSubHandle is specific to the client making the request" (§3.5.2, p. 59). The protocol has no identity of
a client that a server could check a handle against. **Decision:** every `Subscribe` gets a handle of its own,
128 random bits, and whoever knows it can use it. This departs from a binding of the handle to a client and is
in [limitations](../limitations.md#a-serversubhandle-is-not-bound-to-a-client).

## Settled

| No. | Question | Decision |
|---|---|---|
| OQ-3 | The specification names no limits on requests, subscriptions or message size. | Every limit is a field of `server.Config` with a default. |
| OQ-4 | With a deadband and a full buffer, the values that exceeded the deadband can all be discarded (§2.5.4, p. 19). | The latest value of an item is kept. The limit of one item discards the oldest values first; the limit of all items does not ([OQ-32](#oq-32-what-a-full-buffer-that-all-items-share-discards)). |
| OQ-6 | How namespace prefixes in attribute values are resolved. | By the scope rules of XML namespaces, also for prefixes declared again deeper in a document. |
| OQ-7 | The form of faults. | A request that is processed is answered in its SOAP version; the forms, and the version for any other, are in [error mapping](error-mapping.md#faults-on-the-wire). |
| OQ-10 | `SubscriptionPingRate` of 0 lets the server choose (§3.5.1, p. 57). | The server uses `DefaultSubscriptionPingRate`. |
| OQ-12 | `time`, `date` and `duration` in their own type or as `dateTime` and `string` with `ValueTypeQualifier` (§2.7.1, p. 24). | An item value is sent in the form with the qualifier; both forms are accepted. |
| OQ-13 | Where the fault decoder of `internal/soap` looks for the prefix of a fault code. | On the element with the code. The server does not receive faults, so this has no effect on clients. |
