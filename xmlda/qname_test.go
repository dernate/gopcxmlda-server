package xmlda

import "testing"

func TestQName_IsZeroAndString(t *testing.T) {
	var zero QName
	if !zero.IsZero() {
		t.Fatalf("zero value should report IsZero")
	}
	q := QName{Space: Namespace, Local: "E_FAIL"}
	if q.IsZero() {
		t.Fatalf("non-zero QName reported IsZero")
	}
	if got, want := q.String(), "{"+Namespace+"}E_FAIL"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	local := QName{Local: "E_FAIL"}
	if got, want := local.String(), "E_FAIL"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
