// Package quality has the rule that the quality of a value decides whether the
// value is sent, for packages server and subscription.
package quality

import "github.com/dernate/gopcxmlda-server/xmlda"

// ResolveValuePresence implements the quality-driven value-presence rule
// from §3.1.5 p.32 (REQ-QUALITY-002/003/004). Good and Uncertain quality
// require a Value element to be present (Uncertain still requires a
// "reasonable" value). For Bad, "the server will NOT return a value", except
// for a last known one, which the quality then has to say: "If 'Last Known
// Value' is available QualityField = 'badLastKnownValue'". haveLastKnown is
// whether there is a value at all; with any other bad quality it is not one
// to return, whatever it is.
//
// This is independent of, and evaluated
// separately from, the option ReturnItemTime (which gates Timestamp
// presence, not Value presence) — see docs/architecture/data-flow.md.
func ResolveValuePresence(q xmlda.OPCQuality, haveLastKnown bool) bool {
	if q.IsBad() {
		return haveLastKnown && q.QualityField() == xmlda.QualityBadLastKnownValue
	}
	return true
}
