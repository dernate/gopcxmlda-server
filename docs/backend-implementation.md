# Implementing a backend

A backend connects the server to the data: a PLC, a database, a simulation. It implements interfaces of
package [`backend`](../backend/backend.go), which knows nothing of HTTP, SOAP or XML. The vocabulary of
values, qualities and result codes is in package `xmlda`. The doc comments of package `backend` are the
contract; this page explains it. To test an implementation, see [the conformance kit](#the-conformance-kit).

## The interfaces

`server.New` and `server.NewServer` check the `backend.Backend` with its `Validate` method and return
`backend.ErrMissingStatus` or `backend.ErrMissingReader` if a required field is nil.

```go
type Backend struct {
	Status     StatusProvider // required
	Reader     Reader         // required
	Writer     Writer         // nil: read-only
	Browser    Browser        // nil: no Browse
	Properties PropertyReader // nil: no GetProperties
}
```

| Interface | Method | Without it |
| --- | --- | --- |
| `StatusProvider` | `GetStatus` | required |
| `Reader` | `Read` | required |
| `Writer` | `Write` | every written item is `E_ACCESS_DENIED` |
| `Browser` | `Browse` | `Browse` is a fault, `E_NOTSUPPORTED` |
| `PropertyReader` | `GetProperties` | `GetProperties` is a fault, `E_NOTSUPPORTED` |

Two more are optional and are found by a type assertion on the `Reader`:

| Interface | Method | Without it |
| --- | --- | --- |
| `ChangeNotifier` | `WatchItems` | subscriptions poll `Read` |
| `SamplingRateReviser` | `ReviseSamplingRates` | a client gets the rate it asked for, within the server's limits |

With `server.Config.ReadOnly` every written item is `E_ACCESS_DENIED` and `Writer` is not called.

## Rules for all methods

**Calls are concurrent.** Every method can be called from several goroutines at once, the same method too,
unless `server.Config.MaxConcurrentBackendCalls` is 1; the calls then come one after another, still from
different goroutines ([serial devices](#serial-devices)).

**Results match the request.** `Read`, `Write` and `GetProperties` return one `backend.Result` per requested
item, in the same order. `ReviseSamplingRates` returns one rate per request. With the wrong number of
results from `Read`, `Write` or `GetProperties`, every item of the call is answered `E_FAIL`; a wrong number
of rates is ignored.

**Do not change what you have returned.** This covers the slices of a result, what pointers in them point
to, and what a `ChangeEvent`'s `Err` points to. The server does not copy all of it, and reads it after the
method has returned, while other calls run. Changing it then is a data race that can put one item's value
into another's place or end the process, and a lock in the backend does not prevent it.

```go
// Wrong: the next Read, on another goroutine, overwrites what the server still reads.
b.results = b.results[:0]

// Right: a new slice for each call.
results := make([]backend.Result[backend.ItemSample], len(items))
```

A slice that never changes may be returned as often as you like. An `xmlda.Value` cannot be changed at all
and may be kept and shared; its constructors copy the slices they are given.

**Items are named by an `ItemRef`**, the pair `ItemPath` and `ItemName`. The server has already applied an
`ItemPath` that the request gives for a whole list or operation to each item.

**What you are given is yours.** The slices passed to a method, and what pointers in them point to, are for
this call only. The server neither reads nor changes them again, so the backend may keep and change them.
(The `PropertyRequest`s of one call can share their `Names` slice among themselves.)

**Honour the context.** When the server stops waiting for a call, the call's context is done: after
`server.Config.BackendTimeout`, `PollTimeout` or a shorter limit, or when the request or the subscription ends.
Go cannot stop a call, so return then: a method that ignores its context keeps running after the server has answered. Do not
rely on whether `ctx.Err()` is `context.Canceled` or `context.DeadlineExceeded`. See
[server configuration](server-configuration.md#calls-into-the-backend), and `go doc ./backend`, section
"Contexts". Besides being given up, the contexts differ:

| Call | Its context ends |
| --- | --- |
| `Read`, `Write`, `Browse`, `GetProperties` for a request | after `Config.RequestTimeout` (30 s), and for `Read`, `Write` and `Subscribe` at an earlier `RequestDeadline` |
| `GetStatus` for the `GetStatus` operation | after `Config.RequestTimeout`. It is called twice if the client names a `LocaleID` |
| `GetStatus` for the state check of other requests, kept for `StatusCacheTTL` | when the call has returned or is given up after `BackendTimeout`; it has no deadline. With a negative `StatusCacheTTL` each request calls it, with the context of that request |
| `Read` for a polled subscription | after `Config.PollTimeout` (30 s) |
| `WatchItems` | with the subscription |

**A panic in a method**, and `runtime.Goexit`, are caught and logged. In a call made for a request they fail
the request with `E_FAIL`; after a `Write`, a panic of the `Read` that fetches the values only leaves them
out. In a poll the items get `E_FAIL`. In `WatchItems` they lead to polling. In `ReviseSamplingRates` and in
the `GetProperties` for deadbands they fail the `Subscribe` with `E_FAIL`, unlike an error those methods
return.

### Serial devices

Many devices take one request at a time. For such a device set `server.Config.MaxConcurrentBackendCalls: 1`.
The server then never has two calls of one `Handler` inside the backend at once, whatever the method, and the
backend needs no lock for the device against the server. It still needs one for whatever else uses the device:
goroutines of its own, such as those that send the events of a watch, other parts of the application, or a
second `Handler`.

Set two more settings with it, `MaxConcurrentPolls: 1` and `PollTimeout` to little more than the device's
slowest answer, well below half of `RequestTimeout`, and keep `BackendTimeout` well above `PollTimeout`, at
least twice as long; the default will do ([server
configuration](server-configuration.md#one-bound-for-all-backend-calls) says why, and what the bound costs).

A call keeps its slot until the method has returned, also if the server has given it up by then. So a method
should give up as soon as its context ends, and return only when the device can take the next request: one
that returns while the device is still working gives the slot away too early, and one that never returns stops
everything. Put items on unreliable devices into subscriptions of their own, and few of them on a serial
device.

A lock in the backend lets a waiting call give up with its context:

```go
type device struct {
	lock chan struct{} // capacity 1: one access at a time
}

func (d *device) acquire(ctx context.Context) error {
	select {
	case d.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *device) release() { <-d.lock }
```

## Errors and result codes

There are two channels, and they are not interchangeable.

- A method's **`error`** says that the call failed. For `GetStatus`, `Read`, `Write`, `Browse` and
  `GetProperties` made for a request, including the first `Read` of a `Subscribe`, the client gets a SOAP
  fault. An error of `WatchItems`, `ReviseSamplingRates` or a poll is not a fault; see
  [subscriptions](#subscriptions). Neither is one of the `Read` after a `Write` with `ReturnValuesOnReply`,
  where the write has succeeded and the reply lacks the values, or one of the `GetProperties` for deadbands,
  after which the deadbands are ignored. If a `Read` of watched items, which the server makes after
  `WatchItems` and after a late event, fails, the items keep what they have, and it is made again. If
  `GetStatus` fails at the end of a `SubscriptionPolledRefresh` that was held, the reply is a normal one with
  the server state of the time the request arrived. A `Read` or `Write` that fails after the request's
  `RequestDeadline` has passed gives its items `E_TIMEDOUT` instead.
- **`Result.ResultID`** is the condition of one item. The other items are answered as usual.

An unknown item, a refused value or a device point that cannot be reached is a `ResultID`. Return an `error`
only for what concerns the whole call.

To say which code a fault has, return a `*backend.Error`, directly or wrapped:

```go
return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemName}
```

`Code` is an `E_` code of package `xmlda` or one of your own, and `Err` an optional cause. The client gets
the code and the text for it, **never** `Err`, which is only logged. A `Code` that is missing or does not
begin with `E_` becomes `E_FAIL`. Any other error becomes `E_TIMEDOUT` if it is `context.DeadlineExceeded`
and `E_FAIL` otherwise. `backend.ErrorCodeFor` does this mapping.

`E_FAIL` and `E_OUTOFMEMORY` fit every operation. `E_SERVERSTATE` and `E_TIMEDOUT` fit every method but
`GetStatus`, for which the specification names no other code (§3.2.2, p.45). The server sends the code of
whichever method returned it. Since it asks for the status before any operation, an error of `GetStatus` then
is the fault of whatever the client asked for (not so at the end of a held refresh, see above); to say that
the server cannot work, return `ServerStatus.State` instead of an error. For `Browse` the specification also
names `E_INVALIDCONTINUATIONPOINT`, `E_INVALIDFILTER`, `E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`,
`E_UNKNOWNITEMNAME` and `E_UNKNOWNITEMPATH` (§3.8.2, p.74). For `Read`, `Write` and `GetProperties` it names
no other: what is wrong with one item belongs in its result.

In a `ResultID`, an `S_` code qualifies a value and an `E_` code replaces it. A code that begins with
neither is treated like an `E_` code. The server adds some codes itself:

- `E_ACCESS_DENIED` for writes to a read-only server,
- `E_RANGE` or `E_BADTYPE` where it cannot convert a value to the client's `ReqType`,
- `S_CLAMP` where `WriteOutcome.Clamped` is set and the backend set no code,
- `S_UNSUPPORTEDRATE` in a `SubscribeResponse` and `S_DATAQUEUEOVERFLOW` in a refresh. Each **replaces** an
  `S_` code of the backend on that entry.

`Result.DiagnosticInfo` is free text about one item. It is sent to every client that sets
`ReturnDiagnosticInfo`, so put no secrets into it.

A vendor's code needs its own namespace (§3.1.9, p.38). A reply cannot carry every name: if the name is not
one XML allows, or the namespace is not a URI or has `}` or U+FFFD in it, an `E_` code becomes `E_FAIL`, and
an `S_` code is left out while value and quality stay. Both are logged.

## Status

`GetStatus` returns the state, the start time, texts and the supported locales:

- `State` is used on every request, not only for `GetStatus`. In `failed` every operation but `GetStatus` is
  a fault `E_SERVERSTATE`; in `suspended` and `noConfig`, `Read`, `Write` and `Subscribe` are
  (`server.Config.RequiresFault` changes this). An empty state counts as `running`, an unknown one as
  `failed`.
- `StartTime` stays the same while the process runs.
- `ProductVersion` holds the major, minor and build number of the product (§3.2.2, p.45), for example
  `1.4.217`. The server does not check its form; an empty one is not sent, and logged once.
- `SupportedLocaleIDs` has at least one entry; the first is the default. `""` is the invariant locale
  (§2.4, p.11).

The server keeps one result for `Config.StatusCacheTTL` (250 ms) and uses it for several requests, and it
asks on its own account, with a context that has no locale. The `GetStatus` operation itself always asks.

## Locales

`backend.LocaleFromContext(ctx)` is the locale in which the client gets the result: one of the
`SupportedLocaleIDs`, chosen from what the client asked for, and reported to it as `RevisedLocaleID`. Use it
for descriptions, `StatusInfo`, `VendorInfo` and other texts. `ok` is false if there is none to follow; use
the default. All calls for a subscription have the locale of its `Subscribe`.

A `Writer` that reads numbers or dates from **strings** must not use it: a client asking for `fr` from a
server with `en-US` and `de-DE` gets `en-US`. `backend.RequestedLocaleFromContext(ctx)` is the `LocaleID` as
the client wrote it, unchecked. Answer `E_BADTYPE` for such a string if the Writer does not know that
locale's rules, rather than read `1,5` by another's (§3.4.1, p.53). Values that are not strings do not
depend on the locale.

Tests of a backend can set both with `backend.ContextWithLocale` and `backend.ContextWithRequestedLocale`.

## Values, quality and timestamps

A value is an `xmlda.Value`, made by a constructor: `NewBool`, `NewString`, `NewInt8` to `NewInt64`,
`NewUint8` to `NewUint64`, `NewFloat32`, `NewFloat64`, `NewDecimalValue`, `NewDateTime`, `NewDate`,
`NewTime`, `NewDuration`, `NewBytes`, `NewQNameValue`, `NewQualityValue`, and `NewArrayValue` with
`NewFloat64Array` and the like. The zero `xmlda.Value` is not a value; one that is returned cannot be sent.
The [type mapping](specification/type-mapping.md) lists the XSD types.

- **Text** has to be valid UTF-8 without characters that XML leaves out, such as most control characters
  (`xmlda.ValidText`). Text from a device in another encoding has to be converted, or is returned with
  `NewBytes`.
- **A `dateTime` value is always sent in UTC with milliseconds**, also one made with `NewDateTime` in the
  location `xmlda.NoTimezone`, which gets a `Z`. A `dateTime` without a timezone cannot be sent.
- **A `time` or `date`** without a timezone is made with the location `xmlda.NoTimezone`. Both are sent in an
  `xsd:dateTime` with a `ValueTypeQualifier`; a `time` of 10:00 is `1899-12-30T10:00:00`, with the
  qualifier `xsd:time`.
- **Years.** A `dateTime` or `date` before the year 1 cannot be sent. One after the year 9999 is sent, but
  the server refuses it when a client writes it.
- A value that cannot be encoded costs its item `E_FAIL`; the others are sent.

What a client receives depends on the quality (§3.1.5, p.32):

- With a **good or uncertain** quality, give a value and set `Timestamp`. A zero `Timestamp` is not sent.
- **The timestamp** is the time the device obtained value and quality, if that is available, and else the time
  the backend took or validated them (§2.5.5, p.19). A value read again unchanged gets the later time. An
  array has one timestamp for all its elements.
- With a **bad** quality no value is sent, except for `xmlda.QualityBadLastKnownValue`, the way to show a
  stale last value.
- Where there is **no value**, use `xmlda.NewNil(typeName)` with the item's data type, or
  `xsd:anyType` if it has none. The `Value` element is then left out. Say why with a bad quality or a result
  code, not with a made-up zero.

```go
results[i].Value = backend.ItemSample{
	Value:   xmlda.NewNil(xmlda.QName{Space: xmlda.XSDNamespace, Local: "double"}),
	Quality: xmlda.NewQuality(xmlda.QualityBadCommFailure, xmlda.LimitNone, 0),
}
```

A sample that is left empty (the zero `xmlda.Value`) with a good or uncertain quality and no `E_` code is a
mistake: the client gets a bad quality and the server logs it. `xmlda.NewNil` with a good quality is not
caught: the client gets a good quality and no `Value`.

## Reading

`ReadRequestItem.MaxAge` is the oldest cached value the client accepts; zero asks for the most accurate one,
that is from the device. The conformance kit checks nothing of this. The server also calls `Read` with a `MaxAge` of zero for polls, for the values of a
`Subscribe` and to read back the values after a `Write`. A client's `ReqType` is not the backend's concern: the server converts what `Read`
returns. An item whose name a client left out arrives with an empty `ItemName`; answer it as unknown.

## Writing

Two rules of §3.4.1 (p.52) are the backend's to keep; `go doc ./backend WriteRequestItem` states them
([ADR-023](architecture/decisions/023-writing-qualifiers.md)):

- **Quality and timestamp, both or neither, per item.** If `Quality` or `Timestamp` is set, apply all that
  are given together with the value, or reject the whole item with `E_NOTSUPPORTED`. An item that takes a
  quality takes a timestamp, and both at once.
- **A quality other than good replaces no value.** If `Quality` is set and `!Quality.IsGood()`, and the item
  takes a quality, set the quality, and the timestamp if one is given, and leave the item's value as it was:
  "the value should be some client specific default item value (typically 0 or a Null string), and will be
  ignored by the server". Do not store `Value`, and do not check its type or range. The server passes it on as
  the client sent it.

A write that is refused changes nothing, and a write does not change the item's type.

**Order.** Write the items in the order of the slice, as far as the device and its performance allow. The
specification says "should" (§3.4.1, p.53): "The Server should maintain the order of the write request as much
as possible in performing the actual writes, but the client should not count on any expectation of that order."
The server hands the items over and answers in the order of the request; in which order the device gets them is
the backend's part.

In every other write `Value` is what the item is to get. It is always a value, but can be nil (`Value.IsNil`):
the client wants the item to have none. A backend that has no such state answers `E_BADTYPE`. The server converts nothing on the way in; a backend that
accepts several types uses `Value.ConvertTo` for the item's type:

```go
v, err := item.Value.ConvertTo(xmlda.TypeDouble)
switch {
case errors.Is(err, xmlda.ErrValueOutOfRange):
	results[i].ResultID = xmlda.ErrRange
case err != nil:
	results[i].ResultID = xmlda.ErrBadType
default:
	if err := writeDevice(ctx, item.Ref, v); err != nil { // your function
		results[i].ResultID = backend.ErrorCodeFor(err) // E_FAIL, E_TIMEDOUT or what err says
	}
}
```

`go doc ./xmlda Value.ConvertTo` lists which conversions exist. Its strings are the same for every locale.

A `WriteOutcome` reports what was stored where it differs: `Clamped` for a value limited to the item's range,
and `Value`, `Quality`, `Timestamp`. Point them at copies, never at the live state of an item. For a client
that asked for the values (`ReturnValuesOnReply`) the server uses them if all three are set; otherwise it
calls `Read` for the written items (§3.4.1, p.52).

## Browsing

`Browse` returns the children of `Ref`, one level. A blank `ItemName` is the root. Apply `Filter`,
`ElementNameFilter` and `VendorFilter`, and return at most `MaxElementsReturned` elements (zero: no limit).
`ElementNameFilter` is an expression in the format of OPC Data Access 2.0 and 3.0 for the `Name` of the
elements, `VendorFilter` one of the vendor's own (§3.8.1, p.70); for a filter that the backend cannot use,
return an `Error` with `xmlda.ErrInvalidFilter` instead of ignoring it. The example backend does so for every
`VendorFilter`, since it has none. The conformance kit sends neither of the two. `ReturnAllProperties`,
`PropertyNames` and `ReturnPropertyValues` say which properties each element is to have, as for
`GetProperties`.

- A `Ref` that is not part of the address space, or a filter or continuation point that cannot be used, is
  an `error` with its code. An empty result means that the level exists and has nothing to show.
- The server cuts off elements beyond `MaxElementsReturned` and drops the cursor, so a client cannot reach
  them: apply the limit yourself and return a `ContinuationPoint`.
- A `BrowseElement` with a nil `Ref` is a hint node without an item identity. Report `HasChildren: true` if
  that is not cheap to find out.
- `ContinuationPoint` is your own cursor; set `MoreElements` with it. The server sends it to the client in a
  token that is signed and bound to the request's filters, so a changed or foreign token never reaches the
  backend. It can still be **replayed**, and the address space can have changed: treat it as untrusted
  input, and answer a cursor that no longer fits with `E_INVALIDCONTINUATIONPOINT`. The client can read it,
  so put nothing secret into it.

## Properties

`GetProperties` answers several items. `All` asks for every property; otherwise `Names` lists those to
return, standard names and vendor's, to be compared with `Property.QName()`. The server answers a name
that is missing in the result with `E_INVALIDPID`. `IncludeValues` says whether `Property.Value` is needed;
the property itself is returned either way. The server does not remove properties that were not asked for, so
returning only those in `Names` is the backend's part.

A `Property` has either a standard `ID`, such as `xmlda.PropDataType`, or a `Name` with a `Namespace` of
your own. Set `Property.Ref` only if the property is itself an item that a client can address. A vendor's
property without a namespace is left out and logged (§3.1.10, p.39). `Result.ResultID`
is about the item as a whole, `Property.ResultID` about one property.

A backend that offers `highEU` and `lowEU` for an analog item enables deadbands for it, see below. Give
`highEU`, `lowEU`, `highIR` and `lowIR` for items with analog data only, and `closeLabel` and `openLabel` for
items with discrete data only (§3.1.10, p.41). Neither the server nor the conformance kit checks that.

## Subscriptions

The server manages subscriptions. It reads the items with `Read` when a subscription is created, and then
keeps them current in one of two ways.

**Polling** (no `ChangeNotifier`): the server calls `Read` at each item's sampling rate and reports changes.
A poll is bounded by `Config.PollTimeout`.

**Push** (`ChangeNotifier`): `WatchItems` is called once per subscription with its items and returns a
channel of `ChangeEvent`s. Close the channel when the context is done, or when the watch cannot go on; the
server then polls. An error from `WatchItems` also leads to polling.

The server also reads watched items with `Read`. It does so after the watch has started, so that nothing is
lost in between, and repeats that until each item has been read or has had an event in order. It reads an item
again after an event of it that came late (below). For these reads an item is treated like a polled one: one
that fails is read again at its sampling rate, and one that keeps a `Read` from returning is read by itself,
less often the longer that lasts.

**The server delivers the values of an item in the order of their timestamps**, whatever order you report them
in. Equal timestamps keep the order of arrival, and an event without a timestamp counts as being as late as
the latest one known of the item. A change is dropped if it is older than a value of the item already put into
a reply, or than the value read at the `Subscribe`, also if that reply was lost. `DataBufferOverflow` is not
set; the log has a warning, `subscription: a pushed event was dropped, it is older than what can still be
delivered for the item`.

A client gets an earlier timestamp after a later one in two cases. A refresh with `ReturnAllItems` gives an
unchanged value of a watched item the present time, and a change that arrives later can carry an earlier one.
And a read of the server's own can show that an item's time has gone back: that value is delivered with its
older timestamp, and the order starts again from there. A read of a polled item is always delivered as read;
an older read of a watched item only if it follows a late event and is not older than that event.

What you owe for this:

- **`Read` and the events of an item take their timestamps from the same clock**, with the same resolution.
- **A `Read` is never behind events already sent**, as one from a cache that has not caught up would be. After
  a late event, such a `Read` can leave the client with an old value for good.
- Events should arrive soon: a change that arrives after a newer one has been handed to the client is lost.

Take the timestamp once, and use it for what `Read` returns and for the event:

```go
// changed records a new value of the device and reports it to the watch, whose
// WatchItems was given ctx.
func (d *device) changed(ctx context.Context, ref backend.ItemRef, v float64, events chan<- backend.ChangeEvent) {
	d.mu.Lock()
	sample := backend.ItemSample{
		Value:     xmlda.NewFloat64(v),
		Quality:   xmlda.NewGoodQuality(),
		Timestamp: time.Now(),
	}
	d.values[ref] = sample // what Read returns from now on
	d.mu.Unlock()
	select {
	case events <- backend.ChangeEvent{Ref: ref, Sample: sample}:
	case <-ctx.Done(): // nobody receives any more
	}
}
```

Close the channel only when no `changed` is running and none will be called for this watch any more: a send on
a closed channel panics.

With events stamped by a clock that is behind that of `Read`, changes are dropped, and a client can see an
older value again. The server then reads the item, at first one sampling period of the item after such an
event and later at growing intervals, up to a minute or the sampling period if that is longer; only an event
in order ends that. The client's value can be that old meanwhile, and the time of a read on top. A lag of less
than a minute is caught up with after about two to three times that lag, if the item keeps changing; further
behind, an item that keeps changing gives about one value a minute, or one a sampling period if that is
longer. An item that never answers is read no more often than a polled one. The figures, and what the order
costs a backend that keeps its duties, are in
[limitations](limitations.md#pushed-values-are-put-in-order-of-time-at-a-price).

`WatchRequest.RequestedSamplingRate` is the rate the client was promised and is never zero. **Keeping it is
the backend's job**: the server does not thin events out to that rate
([limitations](limitations.md#pushed-values-are-not-thinned)). It does not report an event that changes nothing
or stays within the deadband, and without `EnableBuffering` it keeps only the latest change until the next
refresh.

**Deadband** is a percentage of the item's engineering unit range, `highEU - lowEU` (§3.5.1, p.57). The
server asks for those two properties of an item subscribed with a deadband, and for an item without both it
reports every change. Deadbands need a `Backend.Properties` that answers within 2 s, or sooner if the
request's deadline is near; if it does not, the server ignores all deadbands of that `Subscribe`.

A refresh may ask to wait (`HoldTime`, `WaitTime`); the server shortens `WaitTime` so that both together stay
within `Config.MaxPolledRefreshWait`.

### Sampling rates

The server cannot know how fast a device can be read. Implement `SamplingRateReviser` if it cannot serve any
rate. `ReviseSamplingRates` gets one `RateRequest` per item and returns, in the same order, the rate it will
achieve:

- `RequestedSamplingRate` is what the client asked for, but no shorter than `Config.MinSamplingRate`.
- **Zero** asks for the fastest practical rate (§2.5.3, p.15). Return the shortest interval at which
  sampling the item makes sense. Expect it often: some clients send 0 when no rate was set.
- `Default` says that the client named no rate, and the request holds the server's default.
- A returned value of zero or less means no opinion. An error leaves all requested rates.
- A returned rate shorter than `Config.MinSamplingRate` is raised to it.

The client gets the returned rate as `RevisedSamplingRate`, with `S_UNSUPPORTEDRATE` if it had asked for a
certain other one. Without a
reviser, and for no opinion on a zero, the fastest rate is `Config.MinSamplingRate` (100 ms by default).

## Vendor data types

A value of a type outside OPC XML-DA and XML Schema (§2.7.1, p.24) is passed through, not interpreted. A
backend can receive one in a `Write` (`Kind()` is `xmlda.KindUnknown`, `TypeName()` its name, `Raw()` a copy
of its content), keep it, compare it with `Equal`, return it from `Read`, and put it into an array of
`xsd:anyType`. `xmlda.NewNil` with its name says that there is none.

**A backend cannot construct such a value with content**, change its content, or rebuild it after a restart
from stored bytes. This is not supported in the first public beta. Stored bytes cannot be turned back:
`xml.Unmarshal` and `json.Unmarshal` into an `xmlda.Value` return an error
([limitations](limitations.md#values-and-types)), and `xml.Marshal` of one writes an empty element,
`json.Marshal` `{}`.

## The conformance kit

Package [`backend/backendtest`](../backend/backendtest/) checks an implementation against the rules on this
page that a test can check.

> **The kit writes to your backend.** It writes to the item that `Fixture.WritableItem` names: the value of
> `Fixture.WriteValue`, also with a quality and timestamp, a quality that is **not good** next to another value,
> and a value of the **wrong type**. After a check that wrote, it writes back the previous value, and the
> quality and the timestamp as far as the backend lets it; a `NOTE` says what it could not restore. It cannot
> restore everything, and nothing is restored if the test process is killed. Run it against a test instance,
> or against items reserved for it, **never against setpoints of a live plant**. Give `WritableItem` a value
> that can be written before the run.

Call it from a test of your own package:

```go
func TestConformance(t *testing.T) {
	backendtest.Run(t, func(t *testing.T) backendtest.Fixture {
		be := newTestBackend(t) // returns a backend.Backend
		return backendtest.Fixture{
			Backend:      be,
			ReadableItem: backend.ItemRef{ItemName: "Test/Temperature"},
			UnknownItem:  backend.ItemRef{ItemName: "Test/NoSuchItem"},
			WritableItem: backend.ItemRef{ItemName: "Test/Setpoint"},
			WriteValue:   xmlda.NewFloat64(42),
		}
	})
}
```

```sh
go test -race -v -timeout 30m ./...
```

The function is called once for each check. Only `ReadableItem` is required. `WritableItem` and `WriteValue`
belong together. `BrowseRoot` is the level a Browse starts at, and `Cleanup` runs after the checks. A check
that needs what the fixture does not describe is skipped.

A backend that passed an earlier conformance kit of this library may fail this one. So does, for example, a
`ChangeNotifier` whose event for a written value has an older `Timestamp` than the `Read` made before the
`Write`: that is an error now, since `Read` and events have to use one clock. The check does not find a lag
that is shorter than the time since the item last changed, if `Read` returns the time of that change, nor a
`Read` that is behind events already sent.

**Cost and limits.** About eleven checks write to `WritableItem`, and each takes about a second to see that the
item keeps the value written back, or 5 to 6 seconds if its value changes by itself. With several calls of
`Run` or a slow device, a run can exceed the 10 minutes that `go test` allows by default, so give a longer
`-timeout`. No call is waited for longer than 30 seconds (a `Read` of several items: one second more for
each further item), and a method that does not return is not judged further. A backend whose calls rightly
take longer cannot be tested with the kit.

**A passing run is not a proof.** Read the `NOTE` lines of `go test -v`, run with `-race`, and read the
section "What the suite cannot detect" in `go doc ./backend/backendtest`.

## An example

[`examples/basic-server/memorybackend`](../examples/basic-server/memorybackend/) implements all interfaces
but `SamplingRateReviser`, and its tests run the conformance kit.
