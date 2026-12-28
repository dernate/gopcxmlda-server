# ADR-018: Result codes and namespaces that no reply can carry are replaced or left out

## Status
Accepted

Date: 2026-12-28

## Context
A backend chooses result codes and, with vendor types, namespaces. A name that is no XML name, or a namespace
that is no URI, makes a strict parser reject the whole reply, the other items included. Failing the operation
instead is no better: after a `Write` the client would write again, after a `Subscribe` it would not cancel.

## Decision
- A success code that cannot be sent is left out; value, quality and state stay.
- An error code that cannot be sent becomes `E_FAIL`.
- A namespace that is no URI, or that contains `}` or U+FFFD, is not sent.
- A value that declares a prefix which is no name is refused (`E_BADTYPE`).
- What is replaced is logged, rate limited (`server/repeatedlog.go`).

## Alternatives considered
- **Fail the operation**: rejected for the reason above.
- **Escape or repair the name**: rejected; it would report a code that nobody defined.

## Consequences
- A reply is always well-formed, whatever a backend returns.
- A backend author sees the mistake in the log, not at the client.
- Tests: `TestImpossibleCode_IsReplaced`, `TestVendorValue_NamespacesAreURIs`.
