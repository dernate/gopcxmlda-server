package xmlda_test

import (
	"encoding"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

var _ encoding.TextUnmarshaler = (*xmlda.Value)(nil)

const cannotDecode = "xmlda: a Value cannot be decoded from text, XML or JSON; " +
	"only the server reads messages; make a Value with a constructor such as NewString"

func TestValue_UnmarshalText(t *testing.T) {
	seven := xmlda.NewInt32(7)
	for name, v := range map[string]xmlda.Value{"zero": {}, "constructed": seven} {
		for _, text := range [][]byte{nil, {}, []byte("1")} {
			got := v
			err := got.UnmarshalText(text)
			if err == nil || err.Error() != cannotDecode {
				t.Errorf("%s value, %q: error %v", name, text, err)
			}
			if !reflect.DeepEqual(got, v) {
				t.Errorf("%s value, %q: changed to %+v", name, text, got)
			}
		}
	}
	if err := new(xmlda.Value).UnmarshalText([]byte("1")); err == nil || err.Error() != cannotDecode {
		t.Errorf("new(Value): error %v", err)
	}
}

// How a decoding ends.
const (
	refused   = "the error of UnmarshalText"
	otherType = "encoding/json's own error for the JSON type"
	silent    = "no error"
)

type (
	valueField   struct{ V xmlda.Value }
	pointerField struct{ V *xmlda.Value }
	attribute    struct {
		V xmlda.Value `xml:"v,attr"`
	}
	chardata struct {
		V xmlda.Value `xml:",chardata"`
	}
	innerxml struct {
		V xmlda.Value `xml:",innerxml"`
	}
	anyElement struct {
		V xmlda.Value `xml:",any"`
	}
	sliceField struct{ V []xmlda.Value }
	embedded   struct {
		xmlda.Value
		N int
	}
	embeddedPointer struct {
		*xmlda.Value
		N int
	}
	ofEmbedded struct{ E embedded }
)

// TestValue_CannotBeDecoded: what encoding/xml and encoding/json do with a
// Value, wherever it is. Whatever the outcome, no Value is changed.
func TestValue_CannotBeDecoded(t *testing.T) {
	seven := xmlda.NewInt32(7)
	preset := func() *xmlda.Value { v := seven; return &v }

	type row struct {
		doc    string
		target any
		want   string
	}
	check := func(t *testing.T, unmarshal func([]byte, any) error, r row) {
		t.Helper()
		name := fmt.Sprintf("%s into %T", r.doc, r.target)
		err := unmarshal([]byte(r.doc), r.target)
		var typeError *json.UnmarshalTypeError
		switch {
		case r.want == silent && err != nil,
			r.want == refused && (err == nil || err.Error() != cannotDecode),
			r.want == otherType && !errors.As(err, &typeError):
			t.Errorf("%s: want %s, got %v", name, r.want, err)
		}
		var values []xmlda.Value
		add := func(v *xmlda.Value) {
			if v != nil {
				values = append(values, *v)
			}
		}
		switch target := r.target.(type) {
		case *xmlda.Value:
			add(target)
		case **xmlda.Value:
			add(*target)
		case *valueField:
			add(&target.V)
		case *pointerField:
			add(target.V)
		case *attribute:
			add(&target.V)
		case *chardata:
			add(&target.V)
		case *innerxml:
			add(&target.V)
		case *anyElement:
			add(&target.V)
		case *embedded:
			add(&target.Value)
		case *embeddedPointer:
			add(target.Value)
		case *ofEmbedded:
			add(&target.E.Value)
		}
		for _, v := range values {
			if !v.Equal(seven) {
				t.Errorf("%s: the value is now %+v", name, v)
			}
		}
	}
	newEmbedded := func() *embedded { return &embedded{Value: seven} }

	t.Run("xml", func(t *testing.T) {
		pointer := preset()
		for _, r := range []row{
			{`<V>1</V>`, preset(), refused},
			{`<V/>`, preset(), refused},
			{`<V>1</V>`, &pointer, refused},
			{`<S><V>1</V></S>`, &valueField{seven}, refused},
			{`<S/>`, &valueField{seven}, silent},
			{`<S><V>1</V></S>`, &pointerField{preset()}, refused},
			{`<S v="1"/>`, &attribute{seven}, refused},
			{`<S/>`, &attribute{seven}, silent},
			{`<S>1</S>`, &chardata{seven}, refused},
			{`<S/>`, &chardata{seven}, refused},
			{`<S><a/></S>`, &innerxml{seven}, silent},
			{`<S><a/></S>`, &anyElement{seven}, refused},
			{`<S><V>1</V></S>`, &sliceField{}, refused},
			{`<V>1</V>`, &[]xmlda.Value{}, refused},
			{`<S><N>1</N></S>`, newEmbedded(), refused},
			{`<S><N>1</N></S>`, &embeddedPointer{}, refused},
			{`<S><E><N>1</N></E></S>`, &ofEmbedded{*newEmbedded()}, refused},
		} {
			check(t, xml.Unmarshal, r)
		}
		// A nil pointer is given a new Value before the method is called.
		var p pointerField
		err := xml.Unmarshal([]byte(`<S><V>1</V></S>`), &p)
		if err == nil || err.Error() != cannotDecode || p.V == nil || p.V.IsValid() {
			t.Errorf("into a nil *Value field: %v, %v", p.V, err)
		}
	})

	t.Run("json", func(t *testing.T) {
		for _, c := range []struct{ doc, want string }{
			{`"x"`, refused},
			{`""`, refused},
			{`{}`, otherType},
			{`1`, otherType},
			{`true`, otherType},
			{`[]`, otherType},
			{`null`, silent},
		} {
			pointer := preset()
			field := `{"V":` + c.doc + `}`
			for _, r := range []row{
				{c.doc, preset(), c.want},
				{c.doc, &pointer, c.want},
				{field, &valueField{seven}, c.want},
				{field, &pointerField{preset()}, c.want},
				{c.doc, newEmbedded(), c.want},
				{c.doc, &embeddedPointer{}, c.want},
				{`[` + c.doc + `]`, &[]xmlda.Value{}, c.want},
				{field, &map[string]xmlda.Value{}, c.want},
			} {
				check(t, json.Unmarshal, r)
			}
		}
		for _, r := range []row{
			{`{}`, &valueField{seven}, silent},
			{`[]`, &[]xmlda.Value{}, silent},
			{`{"N":1}`, newEmbedded(), otherType},
			{`{"E":{"N":1}}`, &ofEmbedded{*newEmbedded()}, otherType},
		} {
			check(t, json.Unmarshal, r)
		}
		// null sets a pointer to nil, as it does with any pointer.
		p := pointerField{preset()}
		if err := json.Unmarshal([]byte(`{"V":null}`), &p); err != nil || p.V != nil {
			t.Errorf("null into a *Value field: %v, %v", p.V, err)
		}
	})
}

// TestValue_UnmarshalTextLeavesOutputAlone: the method is for decoding only.
// encoding/xml and encoding/json write a Value as a structure without exported
// fields, and fmt and slog print it like any structure without methods.
func TestValue_UnmarshalTextLeavesOutputAlone(t *testing.T) {
	type plain xmlda.Value // the same structure, without the methods
	seven := xmlda.NewInt32(7)
	for _, c := range []struct {
		v         any
		xml, json string
	}{
		{seven, `<Value></Value>`, `{}`},
		{&seven, `<Value></Value>`, `{}`},
		{xmlda.Value{}, `<Value></Value>`, `{}`},
		{valueField{seven}, `<valueField><V></V></valueField>`, `{"V":{}}`},
		{[]xmlda.Value{seven}, `<Value></Value>`, `[{}]`},
		{embedded{seven, 3}, `<embedded><N>3</N></embedded>`, `{"N":3}`},
	} {
		if got, err := xml.Marshal(c.v); err != nil || string(got) != c.xml {
			t.Errorf("xml.Marshal(%T) = %s, %v", c.v, got, err)
		}
		if got, err := json.Marshal(c.v); err != nil || string(got) != c.json {
			t.Errorf("json.Marshal(%T) = %s, %v", c.v, got, err)
		}
	}

	logged := func(handler func(*strings.Builder) slog.Handler, v any) string {
		var b strings.Builder
		slog.New(handler(&b)).Info("m", "v", v)
		_, attr, _ := strings.Cut(b.String(), "msg")
		return attr
	}
	text := func(b *strings.Builder) slog.Handler { return slog.NewTextHandler(b, nil) }
	inJSON := func(b *strings.Builder) slog.Handler { return slog.NewJSONHandler(b, nil) }
	for _, v := range []xmlda.Value{{}, seven, xmlda.NewString("a")} {
		p := plain(v)
		for _, format := range []string{"%v", "%+v", "%s"} {
			if got, want := fmt.Sprintf(format, v), fmt.Sprintf(format, p); got != want {
				t.Errorf("%s: %s, want %s", format, got, want)
			}
			if got, want := fmt.Sprintf(format, &v), fmt.Sprintf(format, &p); got != want {
				t.Errorf("%s of a pointer: %s, want %s", format, got, want)
			}
		}
		if got, want := logged(text, v), logged(text, p); got != want {
			t.Errorf("slog text: %s, want %s", got, want)
		}
		if got := logged(inJSON, v); got != `":"m","v":{}}`+"\n" {
			t.Errorf("slog JSON: %s", got)
		}
	}
}
