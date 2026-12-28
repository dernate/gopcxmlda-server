package wire

import (
	"bytes"
	"regexp"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

var fragmentRoot = regexp.MustCompile(`^\s*<[^\s/>]+[^>]*`)

var rootName = regexp.MustCompile(`^\s*<[^\s/>]+`)

// decodeFragment decodes raw, a part of a message without the operation around
// it, as it is read there: in the scope of the operation's
// xmlns="http://opcfoundation.org/webservices/XMLDA/1.0/".
func decodeFragment(raw []byte, v any) error {
	if bytes.Contains(fragmentRoot.Find(raw), []byte(` xmlns="`)) {
		return Decode(raw, v)
	}
	root := rootName.FindIndex(raw)
	in := append([]byte(nil), raw[:root[1]]...)
	in = append(in, ` xmlns="`+xmlda.Namespace+`"`...)
	return Decode(append(in, raw[root[1]:]...), v)
}
