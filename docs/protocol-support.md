# Protocol support

What the server implements of OPC XML-DA 1.0. Page numbers refer to the
[specification](OPCDataAccessXMLSpecification.pdf). Deviations are listed in [limitations](limitations.md).
The library has not been run against a compliance test suite of the OPC Foundation.

## Operations

All eight operations are implemented.

| Operation | Needs from the backend | Notes |
| --- | --- | --- |
| `GetStatus` | `StatusProvider` | Interface version `XML_DA_Version_1_0` |
| `Read` | `Reader` | `MaxAge` is passed to the backend; `ReqType` is converted by the server |
| `Write` | `Writer`, else every item is `E_ACCESS_DENIED` | With `ReturnValuesOnReply`, value and quality after the write; the timestamp if `ReturnItemTime` is set |
| `Subscribe` | `Reader` | Polled, or pushed with `ChangeNotifier`; deadband, sampling rates, buffering, ping rate |
| `SubscriptionPolledRefresh` | | `HoldTime`, `WaitTime`, `ReturnAllItems`, `DataBufferOverflow`, `E_BUSY` for a second refresh of the same subscription |
| `SubscriptionCancel` | | An unknown handle is answered like a known one |
| `Browse` | `Browser`, else fault `E_NOTSUPPORTED` | One level; filters are applied by the backend; continuation points |
| `GetProperties` | `PropertyReader`, else fault `E_NOTSUPPORTED` | Standard and vendor properties |

## SOAP

Requests in SOAP 1.1 and 1.2 are accepted, told apart by the namespace of the envelope. The reply uses the
same version, except for a `VersionMismatch` fault, which follows the `Content-Type`, and a refusal given
before the envelope is processed, which follows the `Content-Type` unless the namespace of the root element
can be made out ([the rule](limitations.md#the-encoding-of-a-request)).

- Envelope: the namespace of SOAP 1.1 or of SOAP 1.2, or none, which is read as SOAP 1.1. Any other namespace
  is a `VersionMismatch` fault, in the form that the `Content-Type` names and without an `Upgrade` header block
  ([limitations](limitations.md#the-form-of-a-versionmismatch-fault)).
- `Header` and `Body` are those in the namespace of the envelope. A request without such a `Body` is a fault.
  Any other element in the envelope is a fault in SOAP 1.2; in SOAP 1.1 and without a namespace it is a fault
  before the `Body`, and after it it is ignored, its `mustUnderstand` included.
- A document type declaration (DOCTYPE) or another markup declaration is a fault. Comments, CDATA sections and
  processing instructions are accepted.
- These refusals are `Client` (SOAP 1.2: `Sender`) faults without an OPC code, apart from `VersionMismatch`
  ([ADR-022](architecture/decisions/022-envelope-and-markup.md)).
- Encodings of requests: UTF-8, UTF-16, ISO-8859-1, Windows-1252 and US-ASCII. A byte-order mark (for UTF-16
  also the first bytes), the `charset` of the `Content-Type` and the XML declaration may each name the
  encoding. Every name has to be a known one and the request the same text in each; none goes before another.
  Without a name it is UTF-8. The full rule, the names and the limits on the `Content-Type` are in
  [limitations](limitations.md#the-encoding-of-a-request)
  ([ADR-024](architecture/decisions/024-request-encodings.md)).

- Method: `POST`; others get 405. The preflight `OPTIONS` of an allowed web origin gets 204, and a request
  from another origin or for an unlisted host 403, whatever its method.
- `Content-Type`: `text/xml`, `application/soap+xml`, `application/xml` or none; others get 415. The
  `SOAPAction` is not needed.
- Replies are `text/xml` for SOAP 1.1 and `application/soap+xml` for SOAP 1.2, in UTF-8.
- A header block with `mustUnderstand` that the server does not know is a `MustUnderstand` fault.

### Faults

An operation that fails as a whole is answered with a SOAP fault (§2.6, p.21); what is wrong with one item is
its `ResultID`, listed in the reply's `Errors`. Every fault has HTTP status 500, see
[limitations](limitations.md#every-soap-fault-has-http-status-500).

| | SOAP 1.1 | SOAP 1.2 |
| --- | --- | --- |
| OPC code | `faultcode` | `Code/Subcode/Value` |
| Class | | `Code/Value`: `Sender` for what the request asks for, `Receiver` otherwise |
| Text | `faultstring` | `Reason/Text` |

`Receiver` is used for `E_BUSY`, `E_SERVERSTATE`, `E_FAIL`, `E_OUTOFMEMORY`, `E_TIMEDOUT` and vendor codes, except where the server
knows the request to be at fault, for example when it exceeds a limit.

### Other refusals

Not every refusal is a SOAP fault: a request from another web origin or for an unlisted host gets 403, a
request body that cannot be received 400, and one that does not arrive in time 408.

The text of `E_NOSUBSCRIPTION` is the one of §3.1.9, also in a reply where only some of the handles are
invalid; `InvalidServerSubHandles` says which.

## Data types

The scalar types and arrays of OPC XML-DA (§2.7, pp.23-25) are read and written, `OPCQuality` included; see
the [type mapping](specification/type-mapping.md). Other built-in types of XML Schema and vendor types are
passed through, with the exceptions in [limitations](limitations.md#values-and-types). `time`, `date` and
`duration` of items are transmitted as `dateTime` and `string` with a `ValueTypeQualifier` (§2.7.1, p.24).

`dateTime` attributes and values of a request are read with or without a timezone; a time without one in
`HoldTime`, `RequestDeadline` or a `Timestamp` is taken as UTC.

## Server state

In the state `failed` every operation but `GetStatus` is a fault `E_SERVERSTATE`, in `suspended` and
`noConfig` `Read`, `Write` and `Subscribe` are (§2.6, p.21). `server.Config.RequiresFault` changes this.

## Not implemented

- WSDL or discovery: the server serves no WSDL.
- Transports other than HTTP(S).
- OPC Alarms and Events.
