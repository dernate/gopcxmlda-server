# Schemas

Used by the tests and by CI to validate the server's responses
(`go run ./internal/schemacheck`). The library does not read them.

| File | Origin | Unchanged copy | Terms |
|---|---|---|---|
| `opcxmlda.xsd` | Transcribed from the schema in the WSDL of the OPC XML-DA Specification 1.0 (OPC Foundation, July 12, 2003), Appendix B | No. Its head lists the departures | Those of the specification, see below |
| `opcxmlda.wsdl` | Transcribed from the messages, port type and binding of the same WSDL | No. Its head lists the departures | Those of the specification, see below |
| `soap11-envelope.xsd` | Written for this repository. It says of itself that it is "not the official SOAP 1.1 schema" and models only what this server sends | Not a copy | [LICENSE](../../LICENSE) of this repository |
| `soap12-envelope.xsd` | The W3C's schema for SOAP 1.2, <http://www.w3.org/2003/05/soap-envelope>, `$Id: soap-envelope.xsd,v 1.2 2006/12/20 20:43:36 ylafon Exp $` | Yes, SHA-256 `3ae8caa9a74e83528cc0e1a59fc12784435e8e0086e890d0e1b04d881c079bec` | W3C Software Notice and License, as its head says; the text is in `W3C-SOFTWARE-LICENSE.txt` |
| `W3C-SOFTWARE-LICENSE.txt` | The text of <http://www.w3.org/Consortium/Legal/copyright-software-19980720> | The words are; the page was HTML | It is the notice itself |
| `soap12-strict.xsd` | Written for this repository: redefines the Body of `soap12-envelope.xsd` to be a Fault or an element of `opcxmlda.xsd` | Not a copy | LICENSE of this repository |
| `xml-lang.xsd` | Written for this repository: declares `xml:lang`, the one attribute that `soap12-envelope.xsd` needs from the W3C's `xml.xsd`. That file is not here | Not a copy | LICENSE of this repository |
| `selftest/*.xml` | Written for this repository: valid and invalid documents, and ones the schema permits that are no reply, that show that the validation works | Not copies | LICENSE of this repository |

## Terms of the OPC XML-DA Specification

The specification has a "Non-Exclusive License Agreement" of the OPC
Foundation on pages 3 and 4, and the OPC Foundation keeps the rights in what
was transcribed from it. The LICENSE of this repository does not cover
`opcxmlda.xsd` and `opcxmlda.wsdl`.
