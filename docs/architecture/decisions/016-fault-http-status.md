# ADR-016: Every SOAP fault has HTTP status 500

## Status
Accepted

Date: 2026-12-27

## Context
SOAP 1.1 over HTTP asks for status 500 for a fault. The SOAP 1.2 HTTP binding asks for 400 if the fault's
code is `Sender`. Microsoft .NET shows only "(400) Bad Request" for a 400 response, so the application does
not get the fault.

## Decision
Every response that carries a SOAP fault has status 500, in both versions. This deviates from the SOAP 1.2
HTTP binding for `Sender` faults. The content of the fault conforms: `Code/Value` is `Sender` or `Receiver`,
and the OPC code is its `Subcode`. Requests that are rejected before SOAP processing (method, media type,
origin, a body that does not arrive) get the HTTP status that says so, without an envelope.

## Alternatives considered
- **400 for `Sender` faults**: rejected for the reason above.

## Consequences
- A client that tells the two kinds of fault apart has to look at the fault, not at the status.
- Monitoring by status sees client mistakes as server errors; `telemetry.Metrics` has the reason.
