# ADR-019: Every reply of the tests is validated against the schemas

## Status
Accepted

Date: 2026-12-28

## Context
The suite decoded the server's replies with `encoding/xml`, which wrote them. That decoder accepts duplicate
attributes and ignores namespaces, so replies that other parsers reject passed. A strict client library as
yardstick covers only what that client reads, and its own gaps decide what counts as right.

## Decision
The yardstick for conformance is the schema of the specification, applied by an external parser to every
distinct response the tests cause: `go run ./internal/schemacheck` records them (build tag
`gopcxmlda_capture`, `internal/capture`) and validates them with `xmllint` against `testdata/schema`, for
SOAP 1.1 and 1.2. Responses that are allowed to differ are listed with a reason in
`internal/schemacheck/known.go`; an entry that no longer occurs fails the run. CI runs it.

Foreign clients remain tests of interoperability (`test/dockerintegration`), not of conformance.

## Alternatives considered
- **Golden files only**: rejected, they cover a few responses.
- **A strict third-party client**: rejected as the yardstick for the reason above.

## Consequences
- A new test adds its replies to the check without further work.
- The check needs `xmllint`.
- The schema is a transcription of the specification's; its departures are listed in its head.
