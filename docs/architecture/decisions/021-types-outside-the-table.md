# ADR-021: Values of other types are passed through, if they can be sent

## Status
Accepted. Supersedes ADR-003.

Date: 2026-12-27

## Context
ADR-003 kept the content of any unknown `xsi:type` as it was and never refused it. What the server accepts it
may later send to other clients, where one unusable value costs them the whole reply.

## Decision
A value of a type the server does not convert has `Kind` `KindUnknown`: type name, content and namespace
declarations are kept (`RawValue`) and written again. It is refused (`E_BADTYPE`) if no reply could carry it:

- A vendor's type needs a namespace that is a URI.
- A built-in type of XML Schema outside the table needs a valid lexical form. `ENTITY`, `ENTITIES`,
  `NOTATION`, `ID`, `IDREF` and `IDREFS` are refused.
- A name that the namespace of XML Schema or of OPC XML-DA does not define is refused.
- The content of a vendor's type and of `xsd:anyType` is not checked for validity against any schema. That
  includes an element inside it that states a type with `xsi:type`: its text is not checked against that type.

What is checked in such content is that it can be written again as well-formed XML: the elements are properly
nested, attributes are unique, names are qualified names, every prefix in an element or attribute name is bound,
the reserved names `xml` and `xmlns` are not redefined, namespaces are URIs, and there are only characters that
XML allows. The bindings that the content uses from outside are kept with it and declared again. Comments,
processing instructions and directives are not written back.

An element of an `ArrayOfAnyType` is a value of its own, and is checked like any other value.

A backend can look at such a value with `Value.Raw` but cannot construct one (ADR-012).

## Alternatives considered
- **Refuse every unknown type**: rejected, "Servers may support values of a type other than those specified
  above" (§2.7.1, p.24).
- **Keep everything** (ADR-003): rejected for the reason above.

## Consequences
- Every accepted value can be sent.
- Whether the content of a vendor's type is valid stays the business of the vendor's schema.
