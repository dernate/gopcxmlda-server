package xmlda

import "testing"

func TestOPCQuality_Predicates(t *testing.T) {
	cases := []struct {
		q              OPCQuality
		good, bad, unc bool
	}{
		{NewGoodQuality(), true, false, false},
		{NewQuality(QualityGoodLocalOverride, LimitNone, 0), true, false, false},
		{NewQuality(QualityBad, LimitNone, 0), false, true, false},
		{NewQuality(QualityBadDeviceFailure, LimitNone, 0), false, true, false},
		{NewQuality(QualityUncertain, LimitNone, 0), false, false, true},
		{NewQuality(QualityUncertainEUExceeded, LimitNone, 0), false, false, true},
	}
	for _, tc := range cases {
		if got := tc.q.IsGood(); got != tc.good {
			t.Fatalf("%s: IsGood() = %v, want %v", tc.q.QualityField(), got, tc.good)
		}
		if got := tc.q.IsBad(); got != tc.bad {
			t.Fatalf("%s: IsBad() = %v, want %v", tc.q.QualityField(), got, tc.bad)
		}
		if got := tc.q.IsUncertain(); got != tc.unc {
			t.Fatalf("%s: IsUncertain() = %v, want %v", tc.q.QualityField(), got, tc.unc)
		}
	}
}

// TestQualityValue_WrongAccessorsReportTypeError keeps the new Kind from
// silently answering accessors meant for other shapes.
func TestQualityValue_WrongAccessorsReportTypeError(t *testing.T) {
	v := NewQualityValue(NewQuality(QualityBad, LimitNone, 0))
	if _, err := v.StringValue(); err == nil {
		t.Error("String() on a quality value returned no error")
	}
	if _, err := v.Int32(); err == nil {
		t.Error("Int32() on a quality value returned no error")
	}
	if _, err := v.Array(); err == nil {
		t.Error("Array() on a quality value returned no error")
	}

	// And the reverse: Quality() must refuse a value that is not one.
	if _, err := NewInt32(1).Quality(); err == nil {
		t.Error("Quality() on an int value returned no error")
	}
	// A nilled quality is a declared type with no value; Quality() must
	// not hand back a zero OPCQuality as though it were data.
	if _, err := NewNil(QName{Space: Namespace, Local: "OPCQuality"}).Quality(); err == nil {
		t.Error("Quality() on an xsi:nil quality returned no error")
	}
}
