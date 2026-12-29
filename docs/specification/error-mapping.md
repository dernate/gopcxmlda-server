# Result codes and faults

The result codes of the specification (§3.1.9, pp. 37-38), when the server produces them and how a backend
does. Deviations are listed in [limitations](../limitations.md).

## Fault or item

An operation that fails as a whole is answered with a SOAP fault and no results (§2.6, p. 21). A condition
of one item or property is a `ResultID` in the reply, and every code used is listed once in `Errors` with
its text, unless the client sets `ReturnErrorText="false"` (by default it is false for `Browse` and
`GetProperties` only).

A backend chooses between the two by what it returns:

- An `error` from a backend method is a fault. The code is that of a `*backend.Error` (`Code`, `Err`);
  `context.DeadlineExceeded` is `E_TIMEDOUT`; anything else, a `*backend.Error` without an `E_` code and a
  panic are `E_FAIL`. `backend.ErrorCodeFor` is this rule. The client never gets the text of `Err`; it
  goes to the log.
- `backend.Result.ResultID`, `backend.Property.ResultID` and `backend.ChangeEvent.ResultID` are codes of
  one item or property. A code that is zero or begins with `S_` comes with the value. An `E_` code means
  there is none: the client gets the code and a bad quality. A code that begins with neither is treated as
  an `E_` code.

## Standard codes

All are in the namespace `http://opcfoundation.org/webservices/XMLDA/1.0/`; package `xmlda` has a variable
for each. "Server" says when the server produces the code itself; a backend can use every code.
"Operations" are those for which §3 lists the code. `E_BADTYPE` and `E_INVALIDITEMID` are listed there but
are missing from the table of §3.1.9.

| Code (`xmlda` variable) | Server | As | Operations in the specification |
|---|---|---|---|
| `S_CLAMP` (`SuccessClamp`) | A write outcome with `Clamped` set and no other code | item | Write |
| `S_DATAQUEUEOVERFLOW` (`SuccessDataQueueOverflow`) | Buffered values of an item were discarded | item | SubscriptionPolledRefresh |
| `S_UNSUPPORTEDRATE` (`SuccessUnsupportedRate`) | An item gets another rate than the one asked for | item | Subscribe |
| `E_ACCESS_DENIED` (`ErrAccessDenied`) | A write while `Config.ReadOnly` is set or there is no `Writer` | item | Read, Write, Subscribe, refresh |
| `E_BADTYPE` (`ErrBadType`) | A value that is no literal of its type, an unknown type, an impossible `ReqType` conversion, a type name or `ReqType` that is too long | item | Read, Write, Subscribe, refresh |
| `E_BUSY` (`ErrBusy`) | A refresh of a subscription that is being refreshed | fault | SubscriptionPolledRefresh |
| `E_FAIL` (`ErrFail`) | A request without items (Read, Write, Subscribe); a failure without a more specific code; a value of the backend that cannot be sent; a malformed attribute of an item | both | all |
| `E_INVALIDCONTINUATIONPOINT` (`ErrInvalidContinuationPoint`) | A continuation point that the server did not issue for this browse | fault | Browse |
| `E_INVALIDFILTER` (`ErrInvalidFilter`) | A `BrowseFilter` that is not `all`, `branch` or `item` | fault | Browse |
| `E_INVALIDHOLDTIME` (`ErrInvalidHoldTime`) | A `HoldTime` too far ahead, with `Config.StrictHoldTime` | fault | SubscriptionPolledRefresh |
| `E_INVALIDITEMID` (`ErrInvalidItemID`) | never | item | Write |
| `E_INVALIDITEMNAME` (`ErrInvalidItemName`) | An `ItemName` longer than `Config.MaxIdentifierLength` | item; fault for Browse | Read, Write, Subscribe, Browse, GetProperties |
| `E_INVALIDITEMPATH` (`ErrInvalidItemPath`) | An `ItemPath` longer than `Config.MaxIdentifierLength` | item; fault for Browse | Read, Write, Subscribe, Browse, GetProperties |
| `E_INVALIDPID` (`ErrInvalidPID`) | A property that was asked for and that the backend did not return | property | GetProperties, Browse |
| `E_NOSUBSCRIPTION` (`ErrNoSubscription`) | A refresh without any valid handle | fault; in `Errors` if only some handles are invalid | SubscriptionPolledRefresh |
| `E_NOTSUPPORTED` (`ErrNotSupported`) | An unknown operation; `Browse` or `GetProperties` without that backend interface; a write of quality or timestamp without a value | fault; item for the write | Write |
| `E_OUTOFMEMORY` (`ErrOutOfMemory`) | A configured limit or overload, see below | fault; also item and property | all, as a fault |
| `E_RANGE` (`ErrRange`) | A number that does not fit its type or the `ReqType`; a `Deadband` outside 0 to 100 | item | Read, Write, Subscribe, refresh |
| `E_READONLY` (`ErrReadOnly`) | never | item | Write |
| `E_SERVERSTATE` (`ErrServerState`) | The server state forbids the operation; a `Subscribe` or waiting refresh while the server shuts down | fault | all but GetStatus |
| `E_TIMEDOUT` (`ErrTimedOut`) | A passed `RequestDeadline` or time limit (`Config.RequestTimeout`) | `RequestDeadline`: fault if passed on arrival, item if it passes during the operation. `RequestTimeout`: fault | all but `SubscriptionCancel`; for `GetStatus` beyond the fault list of p.45 |
| `E_UNKNOWNITEMNAME` (`ErrUnknownItemName`) | never | item; fault for Browse | Read, Write, Subscribe, refresh, Browse, GetProperties |
| `E_UNKNOWNITEMPATH` (`ErrUnknownItemPath`) | never | item; fault for Browse | Read, Write, Subscribe, refresh, Browse, GetProperties |
| `E_WRITEONLY` (`ErrWriteOnly`) | never | item, property | Read, Write, Subscribe, Browse, GetProperties |

The server state rule is `server.DefaultRequiresFault`: in `failed` every operation but `GetStatus`, in
`suspended` and `noConfig` `Read`, `Write` and `Subscribe`. `Config.RequiresFault` replaces it.

## E_OUTOFMEMORY

The server answers overload and most limits of its configuration
([exceptions](../limitations.md#e_outofmemory-also-for-one-item-and-for-overload)) with `E_OUTOFMEMORY`, not
`E_BUSY`. As an item code, which the specification does not list (§2.6, p. 21; §3.6.2, p. 65), it means:

- the value of this item does not fit into the reply within `Config.MaxResponseBytes`, or is larger than
  the server is configured to check; the other items are delivered
- a `ClientItemHandle` is longer than `Config.MaxIdentifierLength`

A value within a few hundred bytes of `Config.MaxResponseBytes` can get this code too.

## Success codes of the server and of a backend

An item has one `ResultID`.

- `S_UNSUPPORTEDRATE` in a `SubscribeResponse` replaces a success code of the backend. The backend's code is
  delivered with a later refresh of the item.
- `S_DATAQUEUEOVERFLOW` in a refresh replaces a success code of the backend.
- `S_CLAMP` for `Clamped` is set only if the backend gave no code.
- An error code of an item is never replaced by a success code.
- In a write reply that was to return the value of a write-only item, `E_WRITEONLY` replaces the code of
  the write, which then appears in `DiagnosticInfo`.

## Vendor codes and codes that cannot be sent

A vendor code is in a namespace of the vendor and begins with `E_` or `S_` (§3.1.9, p. 38). It is passed on
as it is. A code without a namespace is sent and logged, because a client takes it for a standard code.

A code whose name is no XML name, or whose namespace is no URI or contains `}` or U+FFFD, cannot be sent.
An error code becomes `E_FAIL`. A success code is left out; value, quality and subscription state stay.
Both are logged.

## Faults on the wire

Every fault has HTTP status 500 ([limitations](../limitations.md#every-soap-fault-has-http-status-500)).

A request that the server processes is answered in the SOAP version of its `Envelope`, faults included. A
fault that answers a request whose `Envelope` the server does not process is in the version of that `Envelope`
if the root element can be made out and is an `Envelope` that the server would process: in the namespace of
SOAP 1.1, in that of SOAP 1.2, or in none, which is taken for SOAP 1.1. In every other case it is in the
version of the media type: `application/soap+xml` gives SOAP 1.2, anything else, or none, SOAP 1.1. A
`VersionMismatch` therefore goes by the media type.

The root element can be made out if nothing stands before its start tag but a byte-order mark, the XML
declaration, comments, processing instructions, a document type declaration (or another declaration `<!…>`,
but not `<!>`, `<!-x>` or a section `<![…]]>`) and white space (space, tab, carriage return and line feed,
written as such), and the tag can be read in UTF-8, UTF-16 or an encoding that agrees with ASCII. What hides
the root element does so for refusals made while the document is read; a request that this scan accepts and
that is refused later, for a missing `Body`, an unknown operation or content that cannot be decoded, is
answered in the version of its `Envelope`, whatever stands before it. The media type decides although an
`Envelope` may be there:

- if there is no free request slot, since nothing of the request is read then;
- if the request is too large, or there is no request memory for it, and the part that was read of it ends
  before the end of that start tag;
- if something before that tag, or in it, is not well-formed (a `<!` declaration that may not stand there is
  passed over);
- if the server refuses the request at or before that tag and the tag does not end within the first 64 KiB;
- if the prefix of the root element is not declared, which counts as another namespace (`VersionMismatch`).

| | SOAP 1.1 | SOAP 1.2 |
|---|---|---|
| OPC or vendor code | `faultcode` is the code (`q0:E_FAIL`) | `Code/Value` is `Sender` or `Receiver`, the code is in `Code/Subcode/Value` |
| Request that cannot be read | `faultcode` `Client` | `Code/Value` `Sender` |
| Header block with `mustUnderstand` | `faultcode` `MustUnderstand` | `Code/Value` `MustUnderstand` |
| Envelope of an unknown namespace | `faultcode` `VersionMismatch`, unless `Content-Type` is `application/soap+xml` | `Code/Value` `VersionMismatch`, if `Content-Type` is `application/soap+xml` |
| Text | `faultstring` | `Reason/Text` with `xml:lang` |

A request that cannot be read has a text that begins with `malformed request:` or
`invalid <Operation> request:` and says what is wrong. Among the texts after `malformed request:` are these:

- `a document type declaration (DOCTYPE) is not allowed in a SOAP message`
- `a markup declaration (<!…>) is not allowed in a SOAP message`
- `the Envelope has no Body in its namespace`
- `the Envelope holds an element that is neither its Header nor its Body`

For the [encoding of a request](../limitations.md#the-encoding-of-a-request), where `<…>` stands for a value:

- `the document is not valid <UTF-8, UTF-16 or US-ASCII>`
- `the document is not the same text in <encoding> (<what named it>) and in <encoding> (<what named it>)`; what
  named it is `its byte-order mark`, `its first bytes`, `its XML declaration`, `the Content-Type` or
  `nothing else`
- `unsupported character encoding "<name>" in <its XML declaration or the Content-Type> (supported: UTF-8,
  UTF-16, ISO-8859-1, Windows-1252, US-ASCII)`
- `<its XML declaration or the Content-Type> names UTF-16, but the document is not encoded in UTF-16` (also
  `UTF-16BE`, `UTF-16LE`)
- `the Content-Type has a charset that cannot be read`
- `the request has Content-Type headers that differ`
- `the Content-Type is longer than 1024 bytes`
- `XML declaration: <what is wrong>`, `unsupported version "<version>"; only version 1.0 is supported` and
  `XML declaration not at the start of the document`

In SOAP 1.2 the code is the sender's (`Sender`) for `E_ACCESS_DENIED`, `E_BADTYPE`,
`E_INVALIDCONTINUATIONPOINT`, `E_INVALIDFILTER`, `E_INVALIDHOLDTIME`, `E_INVALIDITEMID`,
`E_INVALIDITEMNAME`, `E_INVALIDITEMPATH`, `E_INVALIDPID`, `E_NOSUBSCRIPTION`, `E_NOTSUPPORTED`,
`E_RANGE`, `E_READONLY`, `E_UNKNOWNITEMNAME`, `E_UNKNOWNITEMPATH` and `E_WRITEONLY`, and wherever the
server knows that the request is at fault, such as an empty item list or a request over a size limit.
Otherwise it is `Receiver`.

Some requests get a plain HTTP error and no fault: a method other than POST (405), another media type than
`text/xml`, `application/soap+xml` or `application/xml` (415; no `Content-Type` at all is accepted), a body that does not arrive (408, 400) and a refused origin or
host (403).

## Texts and locales

`xmlda.StandardErrorText` has the English text of each standard code. `Config.ErrorText` replaces them per
code and locale; without a text of its own for a locale, English is sent. A vendor code without a text of
`Config.ErrorText` gets "A vendor-specific error occurred: CODE." or "The operation succeeded with a
vendor-specific condition: CODE.". Where the server has something more specific to say in a fault, such as
which limit was exceeded, it says that in English, after the translated text if there is one. The faults
for too many concurrent requests have a fixed English text.

| Code | Built-in text |
|---|---|
| `E_ACCESS_DENIED` | Access to the requested item or operation was denied. |
| `E_BADTYPE` | The requested data type is invalid or the value could not be converted to it. |
| `E_BUSY` | The server is already processing another request affecting this subscription. |
| `E_FAIL` | The operation failed for an unspecified reason. |
| `E_INVALIDCONTINUATIONPOINT` | The supplied continuation point is invalid or its filters changed. |
| `E_INVALIDFILTER` | The supplied browse filter combination is invalid. |
| `E_INVALIDHOLDTIME` | The supplied hold time is invalid. |
| `E_INVALIDITEMID` | The supplied item identifier is invalid. |
| `E_INVALIDITEMNAME` | The supplied item name is malformed. |
| `E_INVALIDITEMPATH` | The supplied item path is malformed. |
| `E_INVALIDPID` | The requested property ID is not recognized. |
| `E_NOSUBSCRIPTION` | An invalid set of subscription handles was passed to the request. |
| `E_NOTSUPPORTED` | The requested operation or combination of options is not supported. |
| `E_OUTOFMEMORY` | The server has insufficient resources to complete the operation. |
| `E_RANGE` | The supplied value is outside the item's valid range. |
| `E_READONLY` | The item is read-only. |
| `E_SERVERSTATE` | The operation could not complete due to an abnormal server state. |
| `E_TIMEDOUT` | The operation did not complete within the allowed time. |
| `E_UNKNOWNITEMNAME` | The requested item name is not known to the server. |
| `E_UNKNOWNITEMPATH` | The requested item path is not known to the server. |
| `E_WRITEONLY` | The item is write-only. |
| `S_CLAMP` | The supplied value was clamped to the item's valid range. |
| `S_DATAQUEUEOVERFLOW` | Buffered data was discarded due to resource limits. |
| `S_UNSUPPORTEDRATE` | The requested sampling rate is not supported; the closest supported rate was used. |
