// Package element decides which XML elements belong to a protocol. It is what
// xmlda and server have in common of that, without being part of their API.
package element

import "encoding/xml"

// Is reports whether name is that of the element local of the protocol whose
// namespace is space.
//
// An element of the same local name in another namespace is a different
// element, and is skipped like any other that the schema does not have there.
// A Write must not write what another vocabulary calls a <Value>.
func Is(name xml.Name, space, local string) bool {
	return name.Local == local && In(name, space)
}

// In reports whether an element called name can be one of the protocol whose
// namespace is space. The schema of OPC XML-DA has them all in its namespace
// (elementFormDefault="qualified"). One without any namespace is accepted as
// well: strictly it is a different element, too, but no other vocabulary claims
// it, and there are clients that leave the namespace out below the operation,
// such as NothinRandom/pyopcxmlda for the Value of a Write.
func In(name xml.Name, space string) bool {
	return name.Space == space || name.Space == ""
}
