package wire

import (
	"encoding/xml"
	"testing"
)

// TestRootName_WhichDeclarationCounts: the namespace of the root element is
// that of the declaration of its prefix, or of the default namespace if it has
// none, and of no other.
func TestRootName_WhichDeclarationCounts(t *testing.T) {
	const a, b = "http://schemas.xmlsoap.org/soap/envelope/", "http://www.w3.org/2003/05/soap-envelope"
	for doc, want := range map[string]string{
		`<Envelope xmlns="` + a + `">`:                                a,
		`<x:Envelope xmlns="` + b + `" xmlns:x="` + a + `">`:          a,
		`<x:Envelope xmlns:y="` + b + `" xmlns:x="` + a + `">`:        a,
		`<Envelope xmlns:y="` + b + `" xmlns="` + a + `">`:            a,
		`<Envelope xmlns:y="` + b + `">`:                              "",
		`<x:Envelope xmlns="` + a + `">`:                              "x", // not declared
		`<!DOCTYPE e [<!ENTITY q "]>">]><Envelope xmlns="` + a + `">`: a,
		`<!doctype e><!ELEMENT a ANY><Envelope xmlns="` + a + `">`:    a,
	} {
		name, found := RootName([]byte(doc))
		if want := (xml.Name{Space: want, Local: "Envelope"}); !found || name != want {
			t.Errorf("%s: %v %v, want %v", doc, name, found, want)
		}
	}
}
