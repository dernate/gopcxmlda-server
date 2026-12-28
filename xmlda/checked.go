package xmlda

import (
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// A value that a backend returns is checked before it goes into a reply
// (CheckEncodable), and the encoder in package wire may not write one that nobody
// has checked.
// So that this is not done twice, the check that package server makes leaves a
// mark in the value, Value.checked, and the encoder, which calls valuecheck.Check for every
// value, gets the answer without another look at the content.
//
// The mark cannot be on a value with another content than the one that was
// checked:
//
//   - Only checkOnce sets it, after a successful check. Of other packages those
//     of this module can call that, through valuecheck.Check, but not set the
//     mark without it.
//   - Nobody can change a Value: its fields are not exported, and the
//     constructors and accessors copy what they are given and hand out, the
//     bytes and the map of a RawValue included. Copying a marked value copies
//     its content too. The functions that change a value in place,
//     valuecheck.SetRaw and SetDuration, replace it together with its mark.
//   - valuecheck.SharedContent does hand out the content itself, to packages
//     that only read it. A test in internal/layout has the list of them.

// checkOnce is CheckEncodable, unless v has passed it before.
func (v *Value) checkOnce() error {
	if v.checked {
		return nil
	}
	err := v.CheckEncodable()
	v.checked = err == nil
	return err
}

func init() {
	valuecheck.Check = func(value any) error { return value.(*Value).checkOnce() }
	valuecheck.Size = func(value any) (sent, content int64) { return value.(*Value).size() }
	valuecheck.SharedContent = func(value any) any { return value.(*Value).sharedContent() }
	valuecheck.ElementsOf = func(value any) any { return value.(*Value).array.first() }
	valuecheck.SetRaw = func(value, raw any) {
		r := raw.(RawValue)
		*value.(*Value) = Value{kind: KindUnknown, typeName: r.TypeName, raw: r}
	}
	valuecheck.SetDuration = func(value any, literal string) { *value.(*Value) = durationValue(literal) }
	valuecheck.AllowLongNamespace = func(value any) { value.(*Value).longNamespaceOK = true }
}

// size is valuecheck.Size. The first size is smaller for a raw value, whose
// comments are not written.
func (v *Value) size() (sent, content int64) {
	if v.isNil {
		return 0, 0
	}
	switch v.kind {
	case KindUnknown:
		n := int64(len(v.raw.InnerXML))
		if v.typeName.Space == XSDNamespace && !lexical.HasMarkup(v.raw.InnerXML) {
			return n, n
		}
		return 0, n
	case KindArray:
		// Every element has at least <name></name> or <name/> around it.
		tags := int64(len(v.array.elemType) + len("</>"))
		strings := func(n, length int) {
			sent += int64(n)*tags + int64(length)
			content += int64(n) + int64(length)
		}
		switch data := v.array.data.(type) {
		case []Value:
			for i := range data {
				s, w := data[i].size()
				sent += s + tags
				content += w + 1
			}
		case []string:
			for _, s := range data {
				strings(1, len(s))
			}
		case []*string:
			for _, s := range data {
				if s != nil {
					strings(1, len(*s))
				} else {
					strings(1, 0)
				}
			}
		case []Decimal:
			for _, s := range data {
				strings(1, len(s))
			}
		default:
			strings(v.array.Len(), 0)
		}
		return sent, content
	}
	switch val := v.scalar.(type) {
	case string:
		return int64(len(val)), int64(len(val))
	case Decimal:
		return int64(len(val)), int64(len(val))
	case []byte:
		return int64(len(val)), int64(len(val))
	case QName:
		return int64(len(val.Local)), int64(len(val.Local) + len(val.Space))
	case time.Time:
		return int64(len("00:00:00")), 1
	}
	return 1, 1
}

// sharedContent is valuecheck.SharedContent.
func (v *Value) sharedContent() any {
	switch v.kind {
	case KindArray:
		return v.array.data
	case KindUnknown:
		return v.raw
	}
	return v.scalar
}
