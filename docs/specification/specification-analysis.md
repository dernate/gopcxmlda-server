# The specification: overview

The server follows the OPC XML-DA Specification, Version 1.0, status "Released", July 12, 2003, of the OPC
Foundation. This page is a map of it and of the other documents here.

| Document | Content |
|---|---|
| [requirements.md](requirements.md) | What the specification requires of a server, with page numbers |
| [traceability-matrix.md](traceability-matrix.md) | The code and tests for each requirement, and what is not covered |
| [type-mapping.md](type-mapping.md) | Data types, their forms on the wire, conversions |
| [error-mapping.md](error-mapping.md) | Result codes and SOAP faults |
| [open-questions.md](open-questions.md) | Ambiguities of the specification and how they are read |
| [limitations](../limitations.md) | Deviations and limits |

## Where the files come from

- [`docs/OPCDataAccessXMLSpecification.pdf`](../OPCDataAccessXMLSpecification.pdf) is the specification as
  published by the OPC Foundation. Source and copyright: OPC Foundation. It is an unchanged copy, kept as
  the reference this implementation follows. Its license agreement is on pages 3 and 4; the license of this
  repository does not cover it.
- [`testdata/schema/opcxmlda.xsd`](../../testdata/schema/opcxmlda.xsd) and
  [`opcxmlda.wsdl`](../../testdata/schema/opcxmlda.wsdl) are transcribed from the WSDL in Appendix B
  (pp. 83-99) and were compared with it. They are not byte copies: the head of each file lists its
  departures. The replies of the server tests are validated against them. Origin and terms of all schema
  files, the W3C's SOAP 1.2 schema included, are in
  [`testdata/schema/README.md`](../../testdata/schema/README.md).

Appendix B says of its WSDL that it is a snapshot for understanding (p. 83).

## Contents of the specification

| Section | Subject | Pages |
|---|---|---|
| 1 | Introduction | 8-9 |
| 2.1-2.4 | SOAP, namespace, server detection, locales | 10-11 |
| 2.5 | Subscriptions: polled refresh, sampling, deadband, buffering, timestamps | 11-20 |
| 2.6 | Faults and result codes | 21-22 |
| 2.7 | Data types | 23-25 |
| 2.8, 2.9 | Security, compliance | 25-26 |
| 3.1 | Common types: hierarchy of parameters, options, reply, server state, errors, properties | 27-42 |
| 3.2 | GetStatus | 43-46 |
| 3.3 | Read | 47-50 |
| 3.4 | Write | 51-55 |
| 3.5 | Subscribe | 56-61 |
| 3.6 | SubscriptionPolledRefresh | 62-66 |
| 3.7 | SubscriptionCancel | 67-68 |
| 3.8 | Browse | 69-75 |
| 3.9 | GetProperties | 76-79 |
| 4 | Transports | 80 |
| Appendix A | Patent issues | 81-82 |
| Appendix B | Schemas (WSDL) | 83-99 |

The server's side of the protocol is in sections 2 and 3 and Appendix B. Page numbers in these documents are
those in the page footer of the PDF.

## Operations

| Operation | Purpose | Backend interface |
|---|---|---|
| `GetStatus` | State, times, versions and locales of the server | `backend.StatusProvider` |
| `Read` | Values of items, once | `backend.Reader` |
| `Write` | Set values, with quality and timestamp; optionally read back | `backend.Writer` (optional) |
| `Subscribe` | Register items for polled refresh | `backend.Reader`, optionally `backend.SubscriptionSource` and `backend.SamplingRateReviser` |
| `SubscriptionPolledRefresh` | Fetch changes; long poll with `HoldTime` and `WaitTime` | - |
| `SubscriptionCancel` | End a subscription | - |
| `Browse` | One level of the address space; an empty level is a success | `backend.Browser` (optional) |
| `GetProperties` | Properties of items | `backend.PropertyReader` (optional) |

## Captured fault messages

The files under `testdata/faults/` are faults captured from other software, not from this server: a SOAP
1.1 fault with an unqualified code `E_NOSUBSCRIPTION`, a SOAP 1.1 fault for a request that is no XML, and a
SOAP 1.2 fault for an invalid `dateTime`. They test the fault decoder of `internal/soap`.
