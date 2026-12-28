package quality

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

func TestResolveValuePresence(t *testing.T) {
	cases := []struct {
		name          string
		q             xmlda.OPCQuality
		haveLastKnown bool
		want          bool
	}{
		{"good always present", xmlda.NewGoodQuality(), false, true},
		{"uncertain always present", xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0), false, true},
		{"bad without last-known is absent", xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0), false, false},
		{"bad with last-known is present", xmlda.NewQuality(xmlda.QualityBadLastKnownValue, xmlda.LimitNone, 0), true, true},
		{"last-known without a value is absent", xmlda.NewQuality(xmlda.QualityBadLastKnownValue, xmlda.LimitNone, 0), false, false},
		{"bad with a value is absent", xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0), true, false},
		{"another bad with a value is absent", xmlda.NewQuality(xmlda.QualityBadSensorFailure, xmlda.LimitNone, 0), true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveValuePresence(tc.q, tc.haveLastKnown); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
