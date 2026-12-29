# Decision records

A record that is superseded is kept as it was; its status links to the record that replaces it.

| No. | Record | Status | The decision |
|---|---|---|---|
| 001 | [`encoding/xml`](001-encoding-xml.md) | Accepted | XML is read and written with `encoding/xml`, with custom methods where needed. |
| 002 | [Type mapping](002-type-mapping-representation.md) | Accepted | A closed table of types with typed constructors and accessors. |
| 003 | [Unknown types](003-unknown-type-representation.md) | Superseded by [021](021-types-outside-the-table.md) | Values of unknown types are kept as they are and never refused. |
| 004 | [Namespaces](004-namespace-processing.md) | Superseded by [014](014-namespace-processing.md) | One table of prefixes per document; faults as SOAP 1.1. |
| 005 | [Backend errors](005-backend-error-mapping.md) | Superseded by [013](013-backend-error-mapping.md) | The shape of a backend's result picks fault or item code. |
| 006 | [Public API and wire model](006-public-api-vs-wire-model.md) | Superseded by [012](012-public-packages.md) | One set of public structures for both. |
| 007 | [Subscription storage](007-subscription-storage.md) | Accepted | A map with two levels of mutexes and a background reaper. |
| 008 | [Scheduling](008-subscription-scheduling.md) | Superseded by [015](015-subscription-scheduling.md) | A timer per subscription and one semaphore. |
| 009 | [Clock](009-clock-abstraction.md) | Accepted | A small clock interface of the library's own, with a fake. |
| 010 | [`net/http`](010-net-http.md) | Accepted | A plain `http.Handler`, and an optional server around it. |
| 011 | [Limits](011-configuration-limits.md) | Superseded by [020](020-configuration-limits.md) | Every limit is a `Config` field with a default. |
| 012 | [Public packages](012-public-packages.md) | Accepted | Public are the vocabulary, the contract and the server; messages and XML are internal. |
| 013 | [Backend error mapping](013-backend-error-mapping.md) | Accepted | What a backend returns picks the channel, and it can name the code. |
| 014 | [Namespace processing](014-namespace-processing.md) | Accepted | Prefixes are resolved by scope; a reply uses the request's SOAP version. |
| 015 | [Subscription scheduling](015-subscription-scheduling.md) | Accepted | One timer per polled subscription, and budgets for calls that do not return. |
| 016 | [HTTP status of faults](016-fault-http-status.md) | Accepted | Every SOAP fault has status 500. |
| 017 | [Inbound literals](017-strict-inbound-literals.md) | Accepted | Literals of XML Schema, and a named table of tolerated forms. |
| 018 | [Unsendable result codes](018-unsendable-result-codes.md) | Accepted | Codes and namespaces that no reply can carry are replaced or left out. |
| 019 | [Schema validation](019-schema-validation.md) | Accepted | Every distinct reply of the tests is validated against the schemas. |
| 020 | [Configuration limits](020-configuration-limits.md) | Accepted | Limits have defaults and are refused if contradictory; some are fixed. |
| 021 | [Other types](021-types-outside-the-table.md) | Accepted | Values of other types are passed through, if they can be sent. |
| 022 | [Envelope and markup](022-envelope-and-markup.md) | Accepted | Header and Body are those of the envelope's namespace; markup declarations are refused. |
| 023 | [Writing qualifiers](023-writing-qualifiers.md) | Accepted | Quality and timestamp rules are the backend's contract, checked by the conformance kit. |
| 024 | [Request encodings](024-request-encodings.md) | Accepted | Every name of the encoding must give the same text; none goes before another. |
