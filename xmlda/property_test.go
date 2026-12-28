package xmlda

import "testing"

func TestStandardPropertyName(t *testing.T) {
	cases := []struct {
		id   PropertyID
		want string
	}{
		{PropDataType, "dataType"},
		{PropValue, "value"},
		{PropQuality, "quality"},
		{PropTimestamp, "timestamp"},
		{PropAccessRights, "accessRights"},
		{PropScanRate, "scanRate"},
		{PropEUType, "euType"},
		{PropEUInfo, "euInfo"},
		{PropEngineeringUnits, "engineeringUnits"},
		{PropDescription, "description"},
		{PropHighEU, "highEU"},
		{PropLowEU, "lowEU"},
		{PropHighIR, "highIR"},
		{PropLowIR, "lowIR"},
		{PropCloseLabel, "closeLabel"},
		{PropOpenLabel, "openLabel"},
		{PropTimeZone, "timeZone"},
	}
	for _, tc := range cases {
		qn := StandardPropertyName(tc.id)
		if qn.Space != Namespace || qn.Local != tc.want {
			t.Fatalf("PropertyID %d: got %+v, want {%s %s}", tc.id, qn, Namespace, tc.want)
		}
	}
}

func TestStandardPropertyName_Unknown(t *testing.T) {
	if got := StandardPropertyName(9999); !got.IsZero() {
		t.Fatalf("expected zero QName for an unrecognized property ID, got %+v", got)
	}
}
