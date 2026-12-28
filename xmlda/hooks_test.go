package xmlda

import (
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/internal/valuecheck"
)

// TestSetRaw: the decoder's way to make a value of a vendor's type. The value
// is checked like any other before it is sent.
func TestSetRaw(t *testing.T) {
	raw := RawValue{TypeName: QName{Space: "urn:v", Local: "t"}, InnerXML: []byte("1")}
	v := NewInt32(1)
	valuecheck.SetRaw(&v, raw)
	got, err := v.Raw()
	if err != nil || v.Kind() != KindUnknown || v.TypeName() != raw.TypeName || string(got.InnerXML) != "1" {
		t.Errorf("%v %v %+v, %v", v.Kind(), v.TypeName(), got, err)
	}
	if err := valuecheck.Check(&v); err != nil {
		t.Error(err)
	}
	valuecheck.SetRaw(&v, RawValue{TypeName: QName{Space: XSDNamespace, Local: "gYear"}, InnerXML: []byte("x")})
	if valuecheck.Check(&v) == nil {
		t.Error("a year that is none passed, or an earlier check counts for it")
	}
}

func TestAllowLongNamespace(t *testing.T) {
	long := "urn:" + strings.Repeat("n", 1<<12)
	total := 0
	count := func(n int) { total += n }
	valuecheck.Steps.Store(&count)
	defer valuecheck.Steps.Store(nil)
	for _, v := range []Value{NewNil(QName{Space: long, Local: "t"}), NewQNameValue(QName{Space: long, Local: "t"})} {
		total = 0
		if err := v.CheckEncodable(); err != nil || total < len(long) {
			t.Errorf("%d steps for a namespace nobody has looked at, %v", total, err)
		}
		valuecheck.AllowLongNamespace(&v)
		total = 0
		if err := v.CheckEncodable(); err != nil || total >= len(long) {
			t.Errorf("%d steps for a verified namespace, %v", total, err)
		}
	}
}
