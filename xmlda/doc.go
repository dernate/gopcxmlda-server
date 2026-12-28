// Package xmlda has the vocabulary of OPC XML-DA 1.0 that an application and the
// server have in common: values and their types, qualities, result codes, item
// properties, and the names of all of them.
//
// It knows nothing of messages. Reading requests and writing responses is up to
// package server; nothing here can be passed to encoding/xml (see Value).
package xmlda
