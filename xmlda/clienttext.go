package xmlda

import (
	"encoding/xml"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/lexical"
)

// ClientErrorText returns the text of an error from decoding a request for
// the client that sent it: what could not be read and what was expected
// there, in terms of the protocol. The error's own text also has the call
// path through this library and the wording of the Go standard library
// (`strconv.ParseInt: parsing "z": invalid syntax`), which mean nothing to
// the other side. That one belongs in the server's log.
func ClientErrorText(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var num *strconv.NumError
	if errors.As(err, &num) {
		reason := "not an integer"
		switch {
		case errors.Is(num.Err, strconv.ErrRange):
			reason = "out of range"
		case num.Func == "ParseBool":
			reason = "not a boolean"
		case num.Func == "ParseFloat":
			reason = "not a number"
		}
		text = replaceCause(text, num.Error(), num.Num, reason)
	}
	var date *time.ParseError
	if errors.As(err, &date) {
		reason := "not in the format XML Schema defines"
		if strings.HasSuffix(date.Message, "out of range") {
			reason = "no such date or time"
		}
		text = replaceCause(text, date.Error(), date.Value, reason)
	}
	text = packagePrefix.ReplaceAllString(text, "$1")
	return callPath.ReplaceAllString(text, "")
}

// packagePrefix finds the names Go errors begin with, at the start of the
// text and of each error wrapped in it.
var packagePrefix = regexp.MustCompile(`(^|: )(?:(?:xmlda|soap|xml): )+`)

// callPath finds what the decoding functions add on the way out, down to
// the first that names something the client wrote.
var callPath = regexp.MustCompile(`^(?:decoding envelope: |decoding Body content <[^<>]*>: |decoding \w+ request: |scanning namespace declarations: |reading the XML declaration: )+`)

// replaceCause replaces cause in text by reason, with the value it is about
// unless the text in front has that already. Of a long value it is the
// beginning, as a client need not get back all it sent.
func replaceCause(text, cause, value, reason string) string {
	before, after, found := strings.Cut(text, cause)
	if !found {
		return text
	}
	if quoted := strconv.Quote(lexical.Shortened(value)); !strings.Contains(before, quoted) {
		reason = quoted + " is " + reason
	}
	return before + reason + after
}

// attributeError adds to an error from decoding the attributes of start
// which of them it is about. encoding/xml does not say, for those it
// decodes itself.
func attributeError(start xml.StartElement, err error) error {
	var value string
	var num *strconv.NumError
	var date *time.ParseError
	switch {
	case errors.As(err, &num):
		value = num.Num
	case errors.As(err, &date):
		value = date.Value
	default:
		return err
	}
	for _, a := range start.Attr {
		if a.Name.Local == "ClientRequestHandle" || a.Name.Local == "LocaleID" {
			continue // any text will do there, this one included
		}
		if strings.TrimSpace(a.Value) == value {
			return &namedAttributeError{name: a.Name.Local, err: err}
		}
	}
	return err
}

type namedAttributeError struct {
	name string
	err  error
}

func (e *namedAttributeError) Error() string { return e.name + ": " + e.err.Error() }
func (e *namedAttributeError) Unwrap() error { return e.err }
