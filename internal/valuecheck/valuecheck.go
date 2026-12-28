// Package valuecheck lets package server have the values of a reply checked
// once, and know how much work that is, without package xmlda having to export
// the means. A server built with this module has no use for them.
package valuecheck

import "sync/atomic"

// These functions are set by package xmlda. Each takes an *xmlda.Value, whose
// type this package cannot name.
var (
	// Check is Value.CheckEncodable, except that a value which passes
	// remembers it, so that the encoder need not check it again.
	Check func(value any) error
	// Size returns two sizes of the value's content, without looking at more
	// of it than whether it has markup: sent is how many bytes the encoder
	// writes for it at least, content how many there are to read.
	Size func(value any) (sent, content int64)
)

// Counter, if a test has set it, is told how many bytes of a value are read to
// check it.
var Counter atomic.Pointer[func(n int)]

// Measured, if a test has set it, is told how many bytes were encoded to find
// out how much room an item takes in a reply.
var Measured atomic.Pointer[func(n int64)]
