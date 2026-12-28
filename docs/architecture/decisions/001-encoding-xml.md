# ADR-001: Use `encoding/xml`, augmented with custom Marshaler/Unmarshaler only where needed

## Status
Accepted

## Context
The wire format needs: namespace-correct SOAP/OPC XML-DA marshaling and unmarshaling, an XML-DA-specific
generic `Value` type whose encoding depends on run-time type information (`xsi:type`), and QName-attribute
resolution that plain struct-tag mapping can't express (see ADR-004). Options: hand-built string
concatenation (the approach taken by the reference client, which is not part of this repository), a
generic XML tree library (e.g. `etree`), XSD-driven code generation, or `encoding/xml` with targeted custom
`Marshaler`/`Unmarshaler` implementations.

## Decision
Use `encoding/xml` as the primary mechanism, in `internal/wire` and `internal/soap`, with custom
`MarshalXML`/`UnmarshalXML` on the types that need it: among them `wire.ValueElement`, which reads and writes
an `xmlda.Value`, `soap.Fault`, and the elements with a QName-shaped attribute (`ItemProperty`, `ItemValue`,
`SubscribeItemValue`, `OPCError`). `xmlda.Value` itself has no such methods (ADR-012).

## Alternatives considered
- **Hand-built string concatenation** (reference client's approach): rejected — forfeits automatic escaping
  and namespace-correct name resolution, the two things hardest to get right by hand and that `encoding/xml`
  gets right by construction.
- **Generic XML tree library**: rejected as the primary mechanism — would mean re-implementing struct-tag
  style typed mapping on top of it for no net benefit. Retained conceptually only for the narrow
  passthrough of values of other types (ADR-021), and even there `encoding/xml` itself is sufficient.
- **XSD code generation**: rejected — the spec's XSD does not cleanly express the hierarchical-parameter
  override semantics (§3.1.1) or the Good/Bad/Uncertain value-presence rules (§3.1.5); those need
  hand-written Go regardless, so code-gen would only cover the easy portion of the problem.

## Consequences
- `encoding/xml` struct tags without a namespace match by local name only, whatever the namespace and prefix.
  The elements below the operation are therefore filtered by namespace in code (`internal/element`). The
  operation itself is dispatched by namespace URI and local name (`internal/wire/dispatch.go`, ADR-014).
- `encoding/xml` does *not* resolve prefixes inside attribute *values*, and `UnmarshalXMLAttr` receives no
  decoder — both addressed by the prefix table of ADR-014.
- `encoding/xml` accepts documents that a strict parser refuses, both on input and as a check of the server's
  own output; see ADR-014 and ADR-019.
- No third-party XML dependency is introduced.
