# ADR-024: The encoding of a request is what every name of it agrees on

## Status
Accepted

Date: 2026-12-29

## Context
Three things can name the encoding of a request: a byte-order mark (for UTF-16 also the first bytes), the
`charset` of the `Content-Type`, and the XML declaration. They can contradict each other, and clients and HTTP
libraries set them independently. Whichever one a server prefers, the text it then reads can be another than the
sender meant, and in a `Write` it is a value or an item name that reaches the device. XML 1.0 §4.3.3 makes
bytes that are not legal in a document's encoding a fatal error.

## Decision
- Every name has to be in one table, the same for all sources. An unknown name is refused. Two names of the
  table, `ISO_646.irv:1991` and `ISO_8859-1:1987`, can be used in the `Content-Type` only: XML 1.0 allows no
  colon in the encoding name of a declaration.
- The request is decoded under each encoding named. All must succeed and give the same text; otherwise it is
  refused. No source goes before another. Without any name the encoding is UTF-8.
- The XML declaration is read by the grammar of XML 1.0; one that does not match is refused.
- The `Content-Type` is read by `mime.ParseMediaType`, and by a lenient grammar if that rejects it, since SOAP
  1.2 clients send unquoted `action` values. A `charset*` parameter is refused. A header that neither reads is
  refused if it contains "charset".
- Both the header and the declaration are bounded at 1024 bytes.
- A refusal is a fault of the request, and the backend is not called.

## Alternatives considered
- **A fixed precedence** (the byte-order mark, the declaration or the `charset` wins): rejected; it processes
  requests in which one of the names is wrong, without knowing which.
- **Ignore an unknown name**: rejected; the request would be read in an encoding its sender did not name.
- **Ignore a `charset` that cannot be read**: rejected for the same reason.

## Consequences
- A request whose names contradict each other is processed only if it is the same text in each, as ASCII text
  is in UTF-8 and ISO-8859-1. A byte-order mark is part of that: with a UTF-8 byte-order mark,
  `encoding="ISO-8859-1"` is refused also for ASCII text.
- Spellings outside the table are refused, although a lenient reader could guess them.
- An empty parameter in a `Content-Type` that names a `charset` is refused, although HTTP allows it.
- [ADR-022](022-envelope-and-markup.md) says what a request is once it is text. The full rule, with the table of
  names, is in [limitations](../../limitations.md#the-encoding-of-a-request).
- Tests: `TestEncodingRule`, `TestEncodingRule_Bounds`, `TestContentType_Statuses`,
  `TestXMLDeclaration_Malformed`.
