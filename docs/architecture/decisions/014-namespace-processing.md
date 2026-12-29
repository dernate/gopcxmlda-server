# ADR-014: Namespaces are resolved by scope, and replies follow the request's SOAP version

## Status
Accepted. Supersedes ADR-004.

Note, 2026-12-28: the exception to "the reply uses the SOAP version of the request" for an envelope of an
unknown namespace is in [ADR-022](022-envelope-and-markup.md).
Note, 2026-12-29: that sentence holds for a request that the server processes. For any other, see [the rule for
faults](../../specification/error-mapping.md#faults-on-the-wire).

Date: 2026-12-28

## Context
ADR-004 resolved the prefixes in attribute values with one table per document, in which the last declaration
of a prefix won, and emitted every fault as SOAP 1.1. A document that rebinds a prefix would have been read
wrongly, without an error, and a SOAP 1.2 client discards a SOAP 1.1 envelope.

`encoding/xml` resolves the prefixes of element and attribute names, not those inside attribute values or
content, and `xml.UnmarshalerAttr` gets no decoder.

## Decision
- A first pass over the request records for every prefix where its binding changes (`internal/wire`,
  `namespace.go`). A QName in a value is resolved against the binding in scope at its position.
- A document that redefines a reserved prefix or namespace (`xml`, `xmlns`), or has a character reference to a
  code point that XML forbids, is refused as a whole. Other violations of namespace well-formedness that
  `encoding/xml` lets pass, such as an unused `xmlns:p=""`, are not refused.
- The element that names the operation has to be in the namespace of the protocol. Elements below it are those
  in that namespace or in none; an element of the same name in another namespace is ignored
  (`internal/element`).
- The reply, faults included, uses the SOAP version of the request.
- In replies, `xsi:type` is written before the namespace declarations it depends on, because a client library
  reads the type from the first attribute. Declarations that the envelope already makes are not repeated.

## Alternatives considered
- **The flat table of ADR-004**: rejected, because it can change the meaning of a request silently.
- **A full namespace-aware parser**: rejected; it would replace `encoding/xml` for a small gap.

## Consequences
- A client's choice of prefixes never matters.
- Requests are read twice.
- The remaining well-formedness gap is a documented limitation.
