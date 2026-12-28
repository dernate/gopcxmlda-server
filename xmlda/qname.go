package xmlda

import "github.com/dernate/gopcxmlda-server/internal/lexical"

// Namespace is the single XML namespace used by every OPC XML-DA 1.0
// request, response, and standard result code, per §2.2 of the
// specification.
const Namespace = "http://opcfoundation.org/webservices/XMLDA/1.0/"

// XSDNamespace is the namespace of XML Schema, which the types of scalar values
// are in.
const XSDNamespace = "http://www.w3.org/2001/XMLSchema"

// QName is a namespace URI plus a local name. Unlike a "prefix:local"
// string, a QName's identity never depends on which prefix a particular
// document happened to bind to a namespace — see
// docs/architecture/decisions/014-namespace-processing.md.
type QName struct {
	Space string
	Local string
}

// IsZero reports whether q is the zero QName (no namespace, no local name).
func (q QName) IsZero() bool { return q.Space == "" && q.Local == "" }

// String returns a Clark-notation representation ("{space}local") suitable
// for logging and error messages. It is never used for equality checks: a
// namespace or name of more than 256 bytes is shortened, because one
// declaration in a request can turn up in the message about each of its items.
func (q QName) String() string {
	if q.Space == "" {
		return lexical.Shortened(q.Local)
	}
	return "{" + lexical.Shortened(q.Space) + "}" + lexical.Shortened(q.Local)
}
