// Package valuecheck is what packages server, wire and subscription may do with an
// xmlda.Value and an application may not: have the values of a reply checked
// once, know how much work that is, read them without a copy, and make the values that only a request can
// have. Package xmlda would otherwise have to export the means. A server built
// with this module has no use for them, and one of them, SetRaw, it must not
// have: that a value which passes Value.CheckEncodable can be sent rests on raw
// content having come through the decoder.
package valuecheck

import "sync/atomic"

// These functions are set by package xmlda when it is initialized. Each takes
// an *xmlda.Value, whose type this package cannot name.
var (
	// Check is Value.CheckEncodable, except that a value which passes
	// remembers it, so that the encoder need not check it again.
	Check func(value any) error
	// Size returns two sizes of the value's content, without looking at more
	// of it than whether it has markup: sent is how many bytes the encoder
	// writes for it at least, content how many there are to read.
	Size func(value any) (sent, content int64)
	// SharedContent returns the content of the value itself, where the accessors
	// return a copy: of an array the slice of its elements ([]float64 for
	// ArrayOfDouble, []string or, if an element is missing, []*string for
	// ArrayOfString, []xmlda.Value for ArrayOfAnyType), of a vendor's type the
	// xmlda.RawValue, of any other what it holds, for example a []byte. It is nil
	// if the value is. What goes over the wire can be large, and is only read.
	// The caller must not change what it gets, nor hand it on.
	SharedContent func(value any) any
	// ElementsOf returns something to tell the elements of an array apart from
	// those of others without looking at them: it is the same (==) for two
	// values if they have the same slice in memory, and nil for a value that is
	// no array, or an empty one.
	ElementsOf func(value any) any
	// SetRaw makes the value one of a type that package xmlda does not know,
	// with the content raw, an xmlda.RawValue. The caller has to have verified
	// that the content is well-formed, with its namespaces, and must not use
	// its bytes and its map any more: they belong to the value now.
	SetRaw func(value, raw any)
	// SetDuration makes the value a duration with the literal, which the caller
	// has verified. In tests it stands for a value that cannot be sent, because
	// xmlda.NewDuration does not return one with a literal that is none.
	SetDuration func(value any, literal string)
	// AllowLongNamespace says of a value just decoded that the names of its
	// namespaces need not be looked at again, however long they are. The
	// caller has to have verified them.
	AllowLongNamespace func(value any)
)

// RawText is set by package wire, which has the parser for it. It returns the
// text of raw, the content of a value of a simple type; ok is false if there is
// an element in it. Without package wire no value with such content exists.
var RawText func(raw []byte) (text string, ok bool)

// Counter, if a test has set it, is told how many bytes of a value are read to
// check it.
var Counter atomic.Pointer[func(n int)]

// CountBytes tells Counter that n bytes of a value are looked at.
func CountBytes(n int) {
	if f := Counter.Load(); f != nil {
		(*f)(n)
	}
}

// Steps, if a test has set it, is told how many entries a search over
// something a client chose the size of has looked at. A request must not be
// able to make that grow faster than itself, and counting shows it where
// measuring time would depend on the machine. Every such search in packages
// xmlda and wire reports here; a new one has to as well.
var Steps atomic.Pointer[func(n int)]

// CountSteps tells Steps that n entries were looked at.
func CountSteps(n int) {
	if f := Steps.Load(); f != nil {
		(*f)(n)
	}
}

// Compared, if a test has set it, is told how many elements two arrays have that
// are compared one by one.
var Compared atomic.Pointer[func(n int)]

// Measured, if a test has set it, is told how many bytes were encoded to find
// out how much room an item takes in a reply.
var Measured atomic.Pointer[func(n int64)]
