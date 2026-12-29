# Interoperability

What the server is tested against, what each of those clients does differently, and how to run the tests.

The server follows the specification and seldom bends to a client's defect. Among the exceptions: it accepts
a few literal spellings that client libraries write
([limitations](limitations.md#some-literals-that-xml-schema-does-not-have-are-accepted)), property names
without a namespace ([limitations](limitations.md#a-property-name-without-a-namespace-is-taken-for-a-standard-one)),
an unquoted `action=urn:a` in the `Content-Type` ([limitations](limitations.md#the-encoding-of-a-request)) and a
`Write` or `Subscribe` without `ReturnValuesOnReply`
([limitations](limitations.md#a-missing-returnvaluesonreply-is-accepted)); it takes the type of a written value
from `ValueTypeQualifier` if `xsi:type` is missing, which pyopcxmlda needs; and it sends every fault with
status 500 because of [.NET](#microsoft-net). Page numbers refer to the
[specification](OPCDataAccessXMLSpecification.pdf).

## Tested clients

| Client | Version | Where | SOAP it sends |
| --- | --- | --- | --- |
| [gopcxmlda](https://github.com/dernate/gopcxmlda) (Go) | v1.4.0 | `test/clientintegration`, in the same process as the server | 1.1 |
| [pyopcxmlda](https://github.com/NothinRandom/pyopcxmlda) (Python) | 0.1.3 | `test/dockerintegration`, 78 checks | 1.1 |
| [opc-xml-da-client](https://github.com/olafklinke/opc-xml-da-client) (Haskell) | commit `8a49b61` | `test/dockerintegration`, 160 checks | 1.2 |
| [zeep](https://docs.python-zeep.org/) (Python), a generic SOAP stack | 4.3.1 | `test/dockerintegration`, 57 checks | 1.1 |

gopcxmlda shares its author with this library, so its tests show that the two agree. pyopcxmlda and the
Haskell client are independent implementations of the protocol; the Haskell client, which continues that of
mlabs-haskell, has a strict parser written from the specification. zeep is not an OPC client: it builds its
proxy from [`opcxmlda.wsdl`](../testdata/schema/opcxmlda.wsdl) and checks replies strictly against the
schema. That WSDL is transcribed from the specification in this repository, so zeep says nothing about the
transcription.

No .NET client is in the test suites.

### The pyopcxmlda of the tests is modified

The image of pyopcxmlda runs
[`relax-optional-attributes.py`](../test/dockerintegration/clients/pyopcxmlda/relax-optional-attributes.py),
which changes two expressions in the installed client. Unmodified, pyopcxmlda 0.1.3 **crashes** on replies
of this server, which are valid against the schema:

- it reads an `xsi:type` on every `BrowseElement`, which nothing requires; the change takes an empty string
  if there is none;
- it reads `QualityField` of the value of the `quality` property, which the schema defaults to `good` and
  the server leaves out then (§3.1.5, p.32); the change takes `good`.

The server does not add either attribute.

## What the clients do

### gopcxmlda v1.4.0

- It asks for a sampling rate of 0, the fastest, for every item whose rate is not set, see
  [server configuration](server-configuration.md#subscriptions).
- A `SubscriptionPolledRefresh` always has `WaitTime="500"` and `ReturnAllItems="false"`.
- QName attributes, such as a result code or a property name, arrive with the prefix the server wrote
  (`opc:E_UNKNOWNITEMNAME`).
- It reads a `dateTime`, `time` or `date` without a timezone as UTC.

### pyopcxmlda 0.1.3

- Besides the two expressions above: its parser for `SubscriptionPolledRefresh` does not look for a fault, so
  `E_NOSUBSCRIPTION` reaches the application as an empty list.
- It writes the type of a value as `xsi:Type`, which is another attribute than `xsi:type`. The server takes
  the type from `ValueTypeQualifier`, if that names a scalar type of XML Schema, so that these writes work.
- It does not look at `ValueTypeQualifier` in replies: a `time`, `date` or `duration` item appears as
  `dateTime` or `string`.
- It writes `True`, `False`, `nan`, `inf` and `-inf`.

### zeep 4.3.1

- A value written has to be given an explicit type: the schema declares `Value` without one, and a value
  without `xsi:type` is `E_BADTYPE`. This applies to any client generated from the WSDL.
- For a `double` it writes `nan`, `inf` and `-inf`, for a `float` `NAN`, `INF` and `-INF`.

### The Haskell client at `8a49b61`

It sends SOAP 1.2 only. It reads the `Subcode` of a fault, `dateTime` with and without a timezone, `NaN`
and `INF`.

- In a `SubscriptionCancelResponse` it looks for `ClientRequestHandle` as a child element; it is an
  attribute (§3.7.2, p.68), so the client reports none.
- It ignores what follows an integer or decimal, so its tests cannot show errors of that kind.
- The server never sends `<Value xsi:nil="true"/>` for an item or names without a prefix, so the client's
  handling of them is not exercised.

## Microsoft .NET

Every fault has status 500 because of Microsoft's .NET SOAP stack, see
[limitations](limitations.md#every-soap-fault-has-http-status-500). The observation behind this is recorded in
[ADR-016](architecture/decisions/016-fault-http-status.md); it is not part of the test suites.

## Things to know when writing a client

- Elements are in the namespace of OPC XML-DA, and result codes, property names and types are QNames:
  compare the namespace URI, not the prefix.
- Replies use the SOAP version of the request, which the server takes from the envelope. A `VersionMismatch`
  fault follows the `Content-Type`; so does a refusal given before the envelope is processed, unless the namespace
  of the root element can be made out ([the rule](limitations.md#the-encoding-of-a-request)).
- Send UTF-8. UTF-16, ISO-8859-1, Windows-1252 and US-ASCII are read too. The byte-order mark, the `charset` of
  the `Content-Type` and the XML declaration must not contradict each other: the server refuses a request that
  is not the same text in every encoding named, and any name it does not know
  ([the encoding of a request](limitations.md#the-encoding-of-a-request)). `charset*` is refused.
- Send the envelope in the namespace of SOAP 1.1 or 1.2, and `Header` and `Body` in the namespace of the
  envelope. An envelope without a namespace is tolerated ([limitations](limitations.md#requests)).
- A request has no document type declaration (DOCTYPE) and no other `<!` construct except comments and CDATA
  sections.
- The `Content-Type` has to be `text/xml`, `application/soap+xml`, `application/xml` or absent; others get 415.
- A missing `Value` means that there is none.
- `time`, `date` and `duration` arrive as `dateTime` or `string` with a `ValueTypeQualifier` (§2.7.1, p.24).
  Both forms are accepted in requests.

## Running the tests

The tests against gopcxmlda:

```sh
cd test/clientintegration && go test ./...
```

The tests with containers need Docker; a rootless daemon is enough:

```sh
cd test/dockerintegration && DOCKER_HOST=unix:///run/user/$(id -u)/docker.sock go test -timeout 70m ./...
```

The first run builds the Haskell client with all its dependencies, which takes a while. `DOCKERINTEGRATION_CLIENTS=pyopcxmlda,zeep` runs only those clients. The suite also has a soak
test of 30 seconds (`DOCKERINTEGRATION_SOAK` changes that; `-short` skips it).

Every reply that the tests of the library and of `test/clientintegration` produce is validated against the
specification's schema, transcribed in [`testdata/schema`](../testdata/schema/). This needs `xmllint`:

```sh
go run ./internal/schemacheck
```

The exceptions, each with its reason, are listed in
[`internal/schemacheck/known.go`](../internal/schemacheck/known.go) and printed by every run. Replies of the
container tests are not collected.
