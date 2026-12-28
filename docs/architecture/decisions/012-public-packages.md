# ADR-012: The public packages are the vocabulary and the contract; messages are internal

## Status
Accepted. Supersedes ADR-006.

## Context
ADR-006 kept one package, `xmlda`, for the values an application works with and for the structures of all
requests and responses, because `server` needs both. So everything was public, although an application needs only a
small part of `xmlda`. The other types, and the packages `soap` and `subscription`, are details of how the
server does its work. With the first release each of them would become a promise, and every change to how a
message is read or written a breaking one.

## Decision
Public is what an application needs to implement a backend and to run a server:

- `xmlda`: values, qualities, result codes and names. It does not depend on `encoding/xml`.
- `backend` and `backend/backendtest`: the contract, and tests for those who implement it.
- `server`, and what its `Deps` take: `clock` (with `clock/clocktest`) and `telemetry`.

The rest of the library is below `internal/` (the example program under `examples/` is neither):

- `internal/wire`: the requests and responses of the 8 operations, and how values and qualities are read and
  written. A value is written as a `wire.ValueElement`; `xmlda.Value` has no methods for `encoding/xml`.
- `internal/soap`, `internal/subscription`: as before, but not public.
- `internal/lexical`, `internal/valuecheck`, `internal/quality`, `internal/element`, `internal/repeated`: what
  more than one package needs.
- `internal/capture`, `internal/schemacheck`, `internal/logtest`, `internal/layout`: for the tests of this
  module (ADR-019).

There is still no second set of structures that mirrors the first, which is what ADR-006 decided against:
`server` works with the structures of `internal/wire`, and a backend never sees them.

`internal/layout` has tests for these rules. `test/consumer` is a module with a path of its own, for which the
compiler enforces them, and builds a server from the public packages alone.

## Alternatives considered
- **Everything public, marked as unstable**: rejected. A user finds out about the mark after the change.
- **`xmlda` internal too, with a new vocabulary package**: rejected. The name fits what is left in it, and
  every backend imports it already.
- **A public constructor for the content of a vendor's type**: rejected for now. `Value.CheckEncodable`
  promises that a value that passes can be sent, and rests on such content having come through the decoder. It
  can be added later without breaking anybody.

## Consequences
- Requests and responses can change without a new major version.
- `encoding/xml` writes a bare `xmlda.Value` as an empty element. Code in `internal/wire` has to use
  `ValueElement`; its tests go through every place where a value can be.
- `xmlda` cannot name a function of `internal/wire`, and `internal/wire` cannot see the fields of a `Value`.
  Where one of them needs the other, `internal/valuecheck` has a variable for the function.
