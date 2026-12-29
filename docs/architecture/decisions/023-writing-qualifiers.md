# ADR-023: The rules for writing a quality and a timestamp are met through the backend contract

## Status
Accepted

Date: 2026-12-28

## Context
§3.4.1 (p.52) lets a client write a quality and a timestamp with a value, and two of its sentences pull apart:

> The servers must either support writing none of these qualifying attributes, or they must support writing
> all on a per item basis.

> If a client attempts to write any value, quality, timestamp combination and the server does not support the
> requested combination (which could be a single quantity such as just timestamp), then the server will not
> perform any write and will return the E_NOTSUPPORTED error code.

The same page says that with a quality other than good the value "will be ignored by the server". Whether an
item takes a quality, and what its value is, only the backend knows.

## Decision
- Both rules are part of the contract of `backend.WriteRequestItem`: per item, a quality and a timestamp are
  taken, each and both, or neither; and a `Writer` that writes a quality other than good ignores the value and
  leaves the item's value as it is. The first sentence above is read strictly.
- The server passes value, quality and timestamp on as the client sent them. Some items it answers itself and
  does not hand to the backend, among others: a value that is no literal of its type or names a type that is
  refused (`E_BADTYPE`), a number out of its type's range (`E_RANGE`), an unknown `QualityField` or
  `LimitField` (`E_BADTYPE`), a `VendorField` above 255 (`E_RANGE`), a `Timestamp` it cannot read (`E_FAIL`),
  an item without a `Value` (`E_BADTYPE`), a quality or a timestamp without a value (`E_NOTSUPPORTED`), an
  identifier longer than `Config.MaxIdentifierLength`, and every item of a read-only server
  (`E_ACCESS_DENIED`; a malformed item keeps its own code there). The codes are described in [error mapping](../../specification/error-mapping.md).
- The conformance kit checks both: `WriteQualityAndTimestampAlike` and `WriteBadQualityKeepsTheValue`.

## Alternatives considered
- **The server drops the value of such a write**: rejected, `backend.WriteRequestItem` always has a value, and
  only the backend knows whether the item takes the quality; if it does not, the write is refused as a whole.
- **Allow an item that takes only one of the two**, as the second sentence suggests: rejected, the first says
  "must".

## Consequences
- A backend that relies on "which could be a single quantity such as just timestamp", takes a quality or a
  timestamp and answers the other `E_NOTSUPPORTED`, fails the conformance kit. The kit does not judge another
  code for the other.
- A backend that does not keep the second rule stores a client's placeholder. The kit finds it for the item it
  writes to, within the limits that its package documentation states.
- See [implementing a backend](../../backend-implementation.md#writing) and
  [OQ-29](../../specification/open-questions.md#oq-29-which-combinations-of-value-quality-and-timestamp-a-server-may-refuse).
