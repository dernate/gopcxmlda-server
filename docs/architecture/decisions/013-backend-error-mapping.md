# ADR-013: What a backend returns picks the channel, and it can name the code

## Status
Accepted. Supersedes ADR-005.

Date: 2026-12-26

## Context
The specification has two error channels: a SOAP fault for the operation as a whole, and a `ResultID` per
item. ADR-005 let the shape of a backend's return value pick the channel. That holds, but it did not say which
codes a backend may name, how a success code goes with a value, or what happens to a result list that does
not fit the request.

## Decision
- A non-nil `error` from a backend method is a failure of the whole operation. `backend.ErrorCodeFor` maps it,
  for faults and for subscribed items alike: the `Code` of a `*backend.Error` (found with `errors.As`) if it
  begins with `E_`, else `E_TIMEDOUT` for `context.DeadlineExceeded`, else `E_FAIL`. A backend may name any
  code, its vendor's included.
- The client gets the code and the server's text for it, never the error's own text, which goes to the log.
- Per item, `backend.Result[T].ResultID` (and `ResultID` in a `ChangeEvent` or a `Property`) holds the code.
  An `S_` code goes with a value, an `E_` code takes it away.
- `Read`, `Write` and `GetProperties` results are matched to items by position. A list of the wrong length
  fails every item with `E_FAIL`.
- The server state is checked before any operation-specific call (`Config.RequiresFault`).

## Alternatives considered
See ADR-005. In addition:
- **Use as many results as there are** when the count is wrong: rejected. It is unknown from which position on
  they are shifted, so one item's value could be delivered as another's.

## Consequences
- A backend needs no OPC vocabulary for infrastructure failures.
- A `Write` that fails as a whole may or may not have written; the fault or item texts say so.
- Codes that no reply can carry are replaced (ADR-018).
