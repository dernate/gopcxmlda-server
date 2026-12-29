# ADR-022: The envelope's namespace decides what a request is, and markup declarations are refused

## Status
Accepted

Date: 2026-12-28

## Context
`encoding/xml` matches an element by its local name unless told otherwise, and hands out document type
declarations and other `<!` constructs wherever they stand, without complaint. A server that relies on this
processes an envelope of any namespace, takes a `Body` of any namespace for the request, and processes a
document with a DOCTYPE. SOAP says that a message has no document type declaration (SOAP 1.1 §3; SOAP 1.2
Part 1 §5), that `Header` and `Body` are in the envelope's namespace (SOAP 1.1 §4; SOAP 1.2 Part 1 §5), and
that an envelope of a version the receiver does not know is a `VersionMismatch` fault (SOAP 1.1 §4.1.2; SOAP
1.2 Part 1 §2.8). Matching by local name also accepts an envelope without any namespace.

## Decision
- The `Envelope` is in the namespace of SOAP 1.1 or of SOAP 1.2. One without a namespace is tolerated and read
  as SOAP 1.1. Any other namespace is a `VersionMismatch` fault, and nothing is processed.
- `Header` and `Body` are the elements of these names in the namespace of the envelope. A request without such
  a `Body` is refused. SOAP 1.2 allows nothing else in the envelope. SOAP 1.1 allows further elements after
  the `Body`: they are not read; before it they are refused. The same holds without a namespace.
- A request with a markup declaration anywhere, that is a `<!` construct other than a comment and a CDATA
  section, is refused as a whole. A document type declaration before the root element is named as such in the
  fault text.
- Processing instructions are accepted and ignored. Both SOAP versions say that a message has none; SOAP 1.2
  also says that a receiver should answer one with a fault.
- The `VersionMismatch` fault has the form that the `Content-Type` names, SOAP 1.2 for
  `application/soap+xml` and SOAP 1.1 otherwise, since the envelope does not say. It has no `Upgrade` header
  block.

No refused request reaches the backend.

## Alternatives considered
- **Match the envelope's parts by local name**: rejected, a server and an intermediary can then read two
  different requests from one document.
- **Refuse an envelope without a namespace**: rejected. The tolerance is kept from the earlier behaviour,
  although none of the tested clients is known to need it.
- **Refuse a document type declaration only before the root element**: rejected; a `<!` construct elsewhere
  makes the document ill-formed, and its request would be processed all the same.
- **Always answer `VersionMismatch` as SOAP 1.1**: rejected, a client that sends
  `application/soap+xml` expects a SOAP 1.2 envelope.

## Consequences
- A request is answered in the SOAP version of its envelope ([ADR-014](014-namespace-processing.md)). The
  exceptions are `VersionMismatch`, which follows the `Content-Type`, and the refusals given before the envelope
  is processed, which go by the namespace of the root element if it can be made out, and otherwise by the
  `Content-Type`; a lack of a request slot goes by the `Content-Type` alone
  ([the rule](../../limitations.md#the-encoding-of-a-request)).
- The tests of the tested clients pass with the namespace rules.
- The form of the `VersionMismatch` fault departs from the letter of SOAP 1.1 §4.1.2, and the missing
  `Upgrade` block from a recommendation of SOAP 1.2 Part 1 §5.4.7
  ([limitations](../../limitations.md#the-form-of-a-versionmismatch-fault)).
- Tests: `TestEnvelopeNamespace`, `TestEnvelopeChildren`, `TestDocumentTypeDeclaration_IsRefused`,
  `TestMarkupDeclaration_IsRefused`, `TestMarkupDeclaration_LookalikesPass`.
