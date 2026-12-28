# ADR-017: Inbound literals are those of XML Schema, with a named table of tolerated forms

## Status
Accepted

Date: 2026-12-28

## Context
A value that a client writes reaches the backend as a Go value. Go's parsers accept texts that are no literals
of XML Schema: `0x1p-2` is 0.25, `1_0` is 10, `T` is true. Writing a guessed value to a device is worse than
refusing it. Some client libraries, on the other hand, write booleans and special numbers with their
language's own means.

## Decision
- A value of a type the server converts has to be a literal of that type, with the whitespace rules of XML
  Schema (`internal/wire`, `literals.go`, `internal/lexical`). Anything else is `E_BADTYPE` for the item, and
  nothing is written.
- The exceptions are listed in one table, `toleratedLiterals`: `true` and `false` in any letter case (not `T`
  or `F`); for `float` and `double`, `nan`, `inf` and `infinity` in any letter case, the infinities with an
  optional sign.
- What the server sends is always canonical: `true`, `false`, `NaN`, `INF`, `-INF`.
- Attributes of requests follow the same rule. A padded enumeration value, such as
  `BrowseFilter=" item "`, is refused.

## Alternatives considered
- **Whatever Go's parsers accept**: rejected, it writes values the client did not mean.
- **XML Schema only**: rejected. The tolerated forms have one possible meaning each, and known clients send
  them.

## Consequences
- A further tolerated form is an entry in the table, with the client that needs it.
- Tests: `TestImpossibleLiterals`, `TestWrite_OnlyLiteralsOfTheType`, `testdata/literals.json`.
