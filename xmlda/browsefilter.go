package xmlda

// BrowseFilter filters Browse results by element kind (§3.8.1, p.70).
type BrowseFilter string

// Standard BrowseFilter values. "all" is the schema's own default for an
// absent BrowseFilter attribute.
const (
	BrowseFilterAll    BrowseFilter = "all"
	BrowseFilterBranch BrowseFilter = "branch"
	BrowseFilterItem   BrowseFilter = "item"
)

// IsValid reports whether f is one of the three values the schema's
// browseFilter enumeration admits.
//
// The empty BrowseFilter is valid and means "all": the server
// substitutes the schema's own default for an absent attribute, so a
// backend never has to guess what "" means, and a decoded-then-encoded
// request keeps the same meaning. Anything else is E_INVALIDFILTER,
// which the server layer rejects rather than forwarding to a backend
// that has no way to make sense of it.
func (f BrowseFilter) IsValid() bool {
	switch f {
	case "", BrowseFilterAll, BrowseFilterBranch, BrowseFilterItem:
		return true
	default:
		return false
	}
}
