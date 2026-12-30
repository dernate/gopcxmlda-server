// Package backend defines the small, composable interfaces an application
// implements to plug its own process-data source into this library. It has
// no knowledge of HTTP, SOAP, or XML encoding — only of OPC XML-DA
// vocabulary, which is package xmlda; see
// docs/architecture/decisions/012-public-packages.md.
//
// # Who may change what
//
// What a backend returns from a method or sends in a ChangeEvent, it must not
// change afterwards: not the elements of a slice, nor what a pointer in them
// points to. The server does not copy all of it, and reads it after the method
// has returned, while other calls may be running. Changing it then is a data
// race, which can put one item's value into another's place or end the
// process, and no lock of the backend's prevents it. So a backend makes a new
// slice for each call, or has one that never changes; that one it may return
// as often as it likes, because the server never changes what it is given.
//
// An xmlda.Value cannot be changed, and may be kept, returned and shared
// freely. Its constructors copy the slices they are given, so a backend can go
// on using a buffer as soon as NewFloat64Array, for example, has returned.
//
// In the other direction, what the server hands to a method is the backend's
// from then on: the slices, and what pointers in them point to, are for this
// call only. The server neither reads their elements again nor changes them,
// so the backend may keep them, and change them.
//
// # Contexts
//
// When the server stops waiting for a call — after server.Config.BackendTimeout
// or PollTimeout, or because the request the call was made for ended — the
// context of the call is done. A backend that honours it leaves nothing
// behind; one that ignores it keeps the call running, and the limits there are
// on such calls are those server.Config.BackendTimeout lists. The GetStatus
// whose answer requests share is made for none of them: its context is done
// after BackendTimeout, not when a request ends. A context handed to WatchItems
// lives as long as the watch.
package backend

import (
	"context"
	"errors"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// ErrMissingStatus and ErrMissingReader are the errors Backend.Validate
// returns (via errors.Is) when a required capability is nil.
var (
	ErrMissingStatus = errors.New("backend: Status is required")
	ErrMissingReader = errors.New("backend: Reader is required")
)

// ItemRef identifies an item the way OPC XML-DA identifies it everywhere:
// ItemPath+ItemName together, or ItemName alone if ItemPath is empty.
type ItemRef struct {
	ItemPath string
	ItemName string
}

// ItemSample is a native-typed value+quality+timestamp triple as returned
// by a backend. Read-type coercion (the request's optional ReqType) is
// not the backend's concern — it is pure xmlda.Value logic performed by
// the server orchestration layer using whatever coercion the Value type
// exposes, so backends never need to know about ReqType.
//
// Whether a client gets Value depends on Quality (§3.1.5 p.32,
// REQ-QUALITY-003): "The server will NOT return a value if the quality is
// Bad", with one exception: "If 'Last Known Value' is available QualityField
// = 'badLastKnownValue'". So a last value that is to be shown although it is
// stale needs xmlda.QualityBadLastKnownValue. With any other bad quality,
// such as QualityBad or QualityBadCommFailure, the client gets the quality
// alone; the server drops Value and Timestamp, and logs that once if Value
// was not nil. If there is no value, set Value to xmlda.NewNil(<the item's
// declared type>) rather than to some arbitrary zero value; the client gets
// no Value element then.
//
// With a quality that is good or uncertain, set Timestamp as well. A zero
// Timestamp is not sent. Set it to the time the device obtained the value and
// quality, if that is available, and else to the time the backend took or
// validated them (§2.5.5, p.19). A value that is read again unchanged gets the
// later time: the time stamp says when the value was known to be accurate. An
// array has one for all its elements.
//
// An ItemSample has nothing in it that could change, so a copy of one is
// independent of it.
type ItemSample struct {
	Value     xmlda.Value
	Quality   xmlda.OPCQuality
	Timestamp time.Time
}

// Result pairs a payload with an OPC result condition. Every backend
// method that reports per-item outcomes (Read, Write, GetProperties)
// returns a slice of Result aligned 1:1 with its request slice. ResultID
// is the zero xmlda.ErrorCode when there is no abnormal condition — see
// docs/architecture/decisions/013-backend-error-mapping.md for why this
// is the one and only channel for item-level conditions, structurally
// distinct from a method's whole-operation error return.
//
// For an item that is read, by Reader.Read or a ChangeEvent, in which ResultID
// and ItemSample mean the same:
//
//   - zero, or an S_ code, such as a vendor's own: the sample is the item's
//     state, and the client gets it, with the code. The value "is useful" then
//     (§2.6, p.21), so there has to be one, or a bad quality that says why
//     there is none. A sample left empty is a mistake: the client gets a bad
//     quality and no value, and the server logs it.
//   - an E_ code: the item cannot be read at present. The sample is ignored,
//     and the client gets the code, a bad quality and no value.
//   - a code that begins with neither is not allowed (§3.1.9, p.38), and is
//     treated like an E_ code.
//
// The backend must not change a slice of Result after it has returned it, nor
// what a Value in it points to.
type Result[T any] struct {
	Value          T
	ResultID       xmlda.ErrorCode
	DiagnosticInfo string
}

// ServerStatus is the server status reported by GetStatus. It is also
// consulted by the server layer on every request (not just GetStatus) to
// evaluate its Config.RequiresFault before any other backend call is made
// (REQ-SERVER-002) — State is the one field every operation's dispatch
// path depends on, not just GetStatus's own response.
//
// The server uses one for more than one request (see
// server.Config.StatusCacheTTL).
type ServerStatus struct {
	// State is the server's current operating condition.
	State xmlda.ServerState
	// StartTime must be constant across the server process's lifetime
	// (REQ-STATUS-003).
	StartTime time.Time
	// ProductVersion holds the "Major", "Minor" and "Build" number of the
	// product (§3.2.2, p.45), for example "1.4.217". The server does not check
	// its form; an empty one is not sent, and logged once.
	ProductVersion string
	// VendorInfo and StatusInfo are locale-specific, see LocaleFromContext.
	VendorInfo string
	StatusInfo string
	// SupportedLocaleIDs must list at least one entry (REQ-STATUS-004). The
	// first one is the default. The empty string is the ID of the invariant
	// locale (§2.4, p.11).
	//
	// The backend must not change the list after it has returned it. If the
	// locales change, return another one.
	SupportedLocaleIDs []string
}

// StatusProvider reports the server's status. Required — every Backend
// must supply one.
//
// The server also asks on its own account, to learn the State and the
// locales. Then LocaleFromContext has none, and the texts are to be in the
// default locale.
type StatusProvider interface {
	// GetStatus returns the status at this moment. The backend must not
	// change what it has returned; the server does not either, so the same
	// SupportedLocaleIDs can be returned every time.
	GetStatus(ctx context.Context) (ServerStatus, error)
}

type (
	localeKey          struct{}
	requestedLocaleKey struct{}
)

// LocaleFromContext returns the locale in which a client gets the result of
// the backend call that ctx belongs to. It concerns texts such as a
// description or StatusInfo, and "values of type 'string' (this is completely
// server-specific)" (§2.4, p.10). For the values a client writes it is the wrong
// one, see RequestedLocaleFromContext.
//
// The ID is one of the ServerStatus.SupportedLocaleIDs in the spelling used
// there, chosen for what the client asked for: the client is told that this is
// the locale that was used. It may be "", the invariant locale, if that is one
// of them.
//
// ok is false if there is no locale to follow. Use the default then. That is so
// if the call is not made for a client, if the backend lists no locales, and in
// a GetStatus for a client that did not name one.
//
// All calls for a subscription, those of ReviseSamplingRates and WatchItems
// included, have the locale of the Subscribe that created it.
func LocaleFromContext(ctx context.Context) (id string, ok bool) {
	id, ok = ctx.Value(localeKey{}).(string)
	return id, ok
}

// ContextWithLocale returns a copy of ctx for which LocaleFromContext returns
// id. The server uses it for its calls, and a backend may in its tests.
func ContextWithLocale(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, localeKey{}, id)
}

// RequestedLocaleFromContext returns the LocaleID of the client's request as it
// is there, unchecked: it may be one that the backend does not support, or no
// locale at all. ok is false if the client named none, which is not the same as
// "", the invariant locale.
//
// It is for a Writer that reads numbers or dates from strings written in the
// client's locale. LocaleFromContext does not tell which one that is: for a
// request in "fr" to a backend with "en-US" and "de-DE" it has "en-US", and for
// one in "de-AT" it has "de-DE". "A server will return E_BADTYPE errors if it
// does not support localized conversions or if it does not support the locale
// specified" (§3.4.1, p.53): so answer xmlda.ErrBadType for such a string if
// the locale requested is not one whose rules the Writer knows, rather than
// read "1,5" by those of another. Values that are no strings do not depend on
// the locale and are to be written whatever it is.
func RequestedLocaleFromContext(ctx context.Context) (id string, ok bool) {
	id, ok = ctx.Value(requestedLocaleKey{}).(string)
	return id, ok
}

// ContextWithRequestedLocale returns a copy of ctx for which
// RequestedLocaleFromContext returns id, like ContextWithLocale.
func ContextWithRequestedLocale(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestedLocaleKey{}, id)
}

// ReadRequestItem is one requested item for Reader.Read. The backend may keep
// or change it.
type ReadRequestItem struct {
	Ref ItemRef
	// MaxAge is the maximum acceptable age of a cached value; zero means
	// "most accurate / force a device read" (REQ-READ-004).
	MaxAge time.Duration
}

// Reader is the one mandatory data-access capability — the subscription
// manager also uses it for Subscribe's validity-check/initial-values step
// and for polling when the backend has no ChangeNotifier.
type Reader interface {
	// Read returns one Result per item in items, in the same order
	// (len(result) == len(items) always). A non-nil error is a
	// whole-operation failure (mapped to a SOAP fault by the server);
	// per-item conditions (E_UNKNOWNITEMNAME, E_ACCESS_DENIED, E_RANGE,
	// E_TIMEDOUT, E_WRITEONLY, E_BADTYPE, ...) go in each Result's
	// ResultID.
	//
	// The backend must not change the slice it has returned: not in its next
	// Read either, which can begin before the server has read this one. items
	// is the backend's to keep or change.
	Read(ctx context.Context, items []ReadRequestItem) ([]Result[ItemSample], error)
}

// WriteRequestItem is one requested item for Writer.Write. A Writer keeps two
// rules of §3.4.1 (p.52) of the specification:
//
// Write Value, Quality and Timestamp all or not at all. If Quality and/or
// Timestamp are non-nil, apply all that are given together with the value, or
// reject the whole item with xmlda.ErrNotSupported (REQ-WRITE-003). Partial
// application (e.g. value written, quality silently dropped) is a
// specification violation. Support both of them for an item or neither: an item
// that takes a quality takes a timestamp, and both at once.
//
// Ignore Value if Quality is not good (Quality != nil && !Quality.IsGood())
// and you write the quality: "In the case of a quality other than Good (and if
// the server supports the writing of QualityField)" the value "will be ignored
// by the server". Set the quality, and the timestamp if one is given, and leave
// the item's value as it was. Value is a placeholder of the client's then, such
// as 0 or an empty string: do not store it, and do not check its type or range.
// The server passes it on as the client sent it. (A write of a quality to an
// item that does not take one is refused as above.)
//
// The backend may keep or change it, and what Quality and Timestamp point to.
type WriteRequestItem struct {
	Ref ItemRef
	// Value is always constructed, but may be nil (Value.IsNil): the client
	// wants the item to have no value. Answer xmlda.ErrBadType if it cannot.
	Value     xmlda.Value
	Quality   *xmlda.OPCQuality
	Timestamp *time.Time
}

// WriteOutcome is the result of writing one item. Value/Quality/Timestamp
// are optional: populate them only if the backend has an updated value
// worth reporting (e.g. after clamping); the server includes them in the
// response only if both the corresponding request option was set and the
// backend provided one.
//
// The server reads what the pointers point to after Write has returned, so they
// must not lead to the state of an item that the backend goes on changing, but
// to copies.
type WriteOutcome struct {
	// Clamped reports whether the value was clamped to the item's valid
	// range; a clamped write still succeeds, reported via
	// xmlda.SuccessClamp (REQ-WRITE-005).
	Clamped   bool
	Value     *xmlda.Value
	Quality   *xmlda.OPCQuality
	Timestamp *time.Time
}

// Writer writes item values. A Backend with a nil Writer (or a
// server.Config with ReadOnly set) is read-only: every Write item
// resolves to xmlda.ErrAccessDenied without any backend call at all
// (REQ-SECURITY-002).
type Writer interface {
	// Write returns one Result per item in items, in the same order
	// (len(result) == len(items) always), and an error only if the whole
	// operation failed.
	//
	// Write the items in the order of items, as far as the device and its
	// performance allow. The specification says "should" (§3.4.1, p.53): "The
	// Server should maintain the order of the write request as much as possible
	// in performing the actual writes, but the client should not count on any
	// expectation of that order." The server hands the items over in the order
	// of the request and answers in that order; in which order the device gets
	// them is the backend's part.
	//
	// The backend must not change the slice it has returned, nor what a
	// WriteOutcome in it points to. items is the backend's to keep or change.
	Write(ctx context.Context, items []WriteRequestItem) ([]Result[WriteOutcome], error)
}

// BrowseRequest is one Browse call (§3.8.1). The backend may keep or change it,
// PropertyNames included.
type BrowseRequest struct {
	// Ref with a blank ItemName means "browse the address space root".
	Ref ItemRef
	// ContinuationPoint is the backend's own private, opaque pagination
	// cursor, exactly as the backend last returned it. The framework wraps
	// it for the wire behind a keyed MAC that also binds the request's
	// filter set, so a cursor arriving here is one THIS server process
	// issued, for THIS filter set, within its configured lifetime
	// (REQ-BROWSE-002).
	//
	// That is an authenticity guarantee, not a validity one, and the
	// distinction matters: a backend must still treat this as untrusted
	// input. A token the server issued can be replayed within its
	// lifetime, and the address space it pointed into may have changed
	// underneath it — so a cursor used as an index, an offset, a key or a
	// path must be range-checked and existence-checked like any other
	// client-supplied value. For a cursor that no longer makes sense return
	// an Error with xmlda.ErrInvalidContinuationPoint, not an empty
	// page, which would tell the client that it has seen everything.
	ContinuationPoint   string
	MaxElementsReturned int
	Filter              xmlda.BrowseFilter
	// ElementNameFilter, if not "", is an expression in the format of OPC Data
	// Access 2.0 and 3.0 for the Name of the elements, the one users read
	// (§3.8.1, p.70). Return only the elements it matches.
	ElementNameFilter string
	// VendorFilter, if not "", is an expression of the vendor's own that filters
	// vendor specific information (§3.8.1, p.70). What it does to the result of
	// ElementNameFilter is not defined. For either filter that the backend
	// cannot use, return an Error with xmlda.ErrInvalidFilter.
	VendorFilter string

	// ReturnAllProperties, PropertyNames and ReturnPropertyValues say which
	// properties BrowseElement.Properties is to have, with the rules of All,
	// Names and IncludeValues of PropertyRequest.
	ReturnAllProperties  bool
	PropertyNames        []xmlda.QName
	ReturnPropertyValues bool
}

// BrowseElement is one entry in a BrowseResult. After Browse has returned it,
// the backend must not change what Ref points to, nor the Properties.
type BrowseElement struct {
	Name string
	// Ref is nil for a non-actionable "hint" node (REQ-BROWSE-005's
	// IsItem-without-identity case).
	Ref *ItemRef
	// IsItem and HasChildren are both required by the wire format; a
	// backend that cannot cheaply determine children should
	// conservatively report HasChildren=true.
	IsItem      bool
	HasChildren bool
	Properties  []Property
}

// BrowseResult is the result of one Browse call. The backend must not change
// the Elements after it has returned them. It may return the same ones again,
// or a part of a list that it keeps, if it never changes that list in place.
type BrowseResult struct {
	Elements []BrowseElement
	// ContinuationPoint is the backend's own opaque cursor for the next
	// page, "" if none. It may consist of any bytes. The client cannot change
	// it, but it can read it.
	ContinuationPoint string
	MoreElements      bool
}

// Browser browses the address space, one level at a time.
//
// If Ref is no part of the address space, or the backend cannot use the
// continuation point or a filter, that is an error with the code for it; see
// Error. An empty result says something else: "If the level … is
// valid, but does not have any children, then the Browse will succeed" (§3.8.2,
// p.73), as it does if the filters leave nothing.
type Browser interface {
	// Browse returns the elements below req.Ref, or a page of them. The
	// backend must not change what it has returned; see BrowseResult. req is
	// the backend's to keep or change.
	Browse(ctx context.Context, req BrowseRequest) (BrowseResult, error)
}

// PropertyRequest requests one item's properties. The backend may keep or
// change it, Names included, but all requests of a call can share their Names.
type PropertyRequest struct {
	Ref ItemRef
	// All requests every property the item has, the vendor's own included.
	// Names is empty then.
	All bool
	// Names are the properties to return, and no others, if All is false.
	// They are names as clients write them, standard or the vendor's own;
	// compare them with Property.QName. One that the item does not have may
	// be left out: the server answers it with E_INVALIDPID.
	Names []xmlda.QName
	// IncludeValues says whether Property.Value is needed. If not, it may be
	// left out; the property itself must not be, because clients ask for
	// values "in addition to the property names" (§3.9.1, p.77).
	IncludeValues bool
}

// Property is one property of an item. It needs a name: either ID, for a
// standard property, or Name together with Namespace, for one of the
// vendor's own.
//
// Give highEU, lowEU, highIR and lowIR for items with analog data only, and
// closeLabel and openLabel for items with discrete data only (§3.1.10, p.41).
// The server does not check that.
//
// The backend must not change a slice of Property after it has returned it, nor
// what a Ref in it points to. Several items may have the same slice.
type Property struct {
	// ID identifies a standard property. Name and Namespace are ignored
	// then.
	ID   xmlda.PropertyID
	Name string
	// Namespace is a URI of the vendor's: such properties "must be qualified
	// with a vendor-specific namespace" (§3.1.10, p.39). Without one, clients
	// would take the name for one of OPC XML-DA's, so the server leaves such
	// a property out and logs that.
	Namespace   string
	Description string
	// Ref is non-nil iff the property is itself a directly addressable
	// item.
	Ref      *ItemRef
	Value    xmlda.Value
	ResultID xmlda.ErrorCode
}

// QName returns the name under which clients see p and ask for it.
func (p Property) QName() xmlda.QName {
	if name := xmlda.StandardPropertyName(p.ID); !name.IsZero() {
		return name
	}
	return xmlda.QName{Space: p.Namespace, Local: p.Name}
}

// PropertyReader reads item properties. The outer Result's ResultID is
// the per-ITEM condition (e.g. E_UNKNOWNITEMNAME ⇒ no properties at
// all); each Property's own ResultID is a per-PROPERTY condition (e.g.
// E_INVALIDPID for one unrecognized property among several valid ones).
//
// The server itself asks for highEU and lowEU of an item that a client
// subscribes to with a Deadband, which is "the percentage of full engineering
// unit range" (§3.5.1, p.57). For an item without both it reports every change.
type PropertyReader interface {
	// GetProperties returns one Result per entry of reqs, in the same order
	// (len(result) == len(reqs) always), and an error only if the whole
	// operation failed.
	//
	// The backend must not change the slices it has returned, neither the
	// outer nor the inner ones. reqs is the backend's to keep or change.
	GetProperties(ctx context.Context, reqs []PropertyRequest) ([]Result[[]Property], error)
}

// WatchRequest is one item to watch, for ChangeNotifier.WatchItems. The backend
// may keep or change it.
//
// The events about the item take their timestamps from the same clock as Read,
// and Read is never behind events already sent (see ChangeEvent).
type WatchRequest struct {
	Ref ItemRef
	// RequestedSamplingRate is the rate the client was promised, after
	// SamplingRateReviser had its say: no more than one change per interval
	// is of interest, and "the client should only expect values at the
	// negotiated SamplingRate" (§2.5.3, p.16). It is never zero. Keeping to
	// it is up to the backend: the server does not thin events to the rate.
	// It treats what an event says as it does what a poll read: it reports
	// nothing that changes neither the result code, the quality nor, beyond
	// the Deadband, the value; of an item without EnableBuffering the client
	// gets the latest change at its next refresh, of one with it every
	// change that the server's buffer limits leave room for.
	//
	// The events need not be in order: the server puts them in that of their
	// timestamps. Read and the events of an item must take their timestamps
	// from the same clock; see ChangeEvent.
	RequestedSamplingRate time.Duration
	// Deadband is 0-100, in percent of the item's engineering unit range,
	// and meaningful only for numbers and arrays of them. The server applies
	// it to the events itself if it can, see PropertyReader. The backend may
	// do so before, to send fewer of them.
	Deadband float64
}

// ChangeEvent is one pushed change from a ChangeNotifier.
//
// ResultID and Sample mean what they do in the Result of an item that is read,
// see there. In particular an event with neither a value nor an E_ code does
// not say that all is well, but that the item has no value: the client gets a
// bad quality.
//
// Each event stands for itself: the next one for the same Ref replaces the
// condition along with the value. So an item recovers with an event that has
// a Sample and no E_ code; one that never does keeps reporting its condition
// until the subscription is cancelled. Neither ends the watch or makes the
// server poll the item.
//
// If the backend's watch is broken more broadly rather than for just one
// item, close the whole channel instead (see ChangeNotifier.WatchItems)
// to trigger the subscription-wide poll-mode fallback.
//
// The server puts the changes that events bring in the order of their
// timestamps, those with the same one in the order of arrival: "values for any
// specific item must be ordered by time for that item" (§2.5.4, p.18). An event
// without a timestamp counts as being as late as the latest one known of the
// item, and so does one with an E_ code that is not older than that: the time of
// a condition makes no other event come too late. An event that is older than a
// value of the item already put into a reply, or than the value read at the
// Subscribe, whether or not a reply carried that one, comes too late. It is
// dropped, and the client does not get it, also if the reply that had the newer
// value never reached it. Once the server has set the item's time back (below),
// the value that did so counts in place of those before it.
// An event without an E_ code ends an E_ condition of the item whatever its
// timestamp, also one that is dropped; the client then gets the latest value the
// server knows.
//
// After an event that is older than a value the server knows of its item, the
// server reads that item, a sampling period of the item later, unless an event
// of it that is not late comes first: that one has brought its present value.
// So a backend whose events only overtake each other is rarely read. While such
// reads are followed by late events again, the next one waits 2, 4, 8 ...
// sampling periods, up to a minute or the sampling period if that is longer. A
// read that fails is made again, of an item no more often than if it were
// polled (see ChangeNotifier). Such a read can be older than what the server
// knows of the item. If it is not older than the last late event that had come
// when it began, the server takes its time for that of the item from then on,
// so that a clock that has been set back does not silence the item: the client
// can then get a value with an older timestamp than one it already has. It can
// also after a refresh with ReturnAllItems, which gives an unchanged value the
// present time: a change that arrives later can carry an earlier one.
//
// What a backend owes for all this: Read and the events of an item take their
// timestamps from the same clock, with the same resolution, and a Read is never
// behind events already sent, as one from a cache that has not caught up would
// be. After a late event, such a Read can leave the client with an old value
// for good. With events stamped by a clock that is behind that of Read, changes
// are lost, and a client can see an older value again before it gets the
// present one. Its value can then be up to a minute old, or a sampling period if
// that is longer, and the time of a read on top. An item that keeps changing and
// whose events are further behind than a minute gives the client about one value
// a minute, or one a sampling period if that is longer.
//
// The server logs a warning for the first event of an item that it drops and, at
// most once an hour, how many followed. Only ten items have such lines of their
// own at a time: all further ones share one, which names the first of them.
//
// A ChangeEvent is sent as a copy, so the backend may use its own again for the
// next one. Only what Err points to must not change any more.
type ChangeEvent struct {
	Ref      ItemRef
	Sample   ItemSample
	ResultID xmlda.ErrorCode
	// Err is the cause of a failure, for the server's log. An event with
	// Err is a failure whatever ResultID says: unless that is an E_ code,
	// the client gets ErrorCodeFor(Err).
	Err error
	// DiagnosticInfo is optional per-item diagnostic text for this event,
	// reported to a client that asked for RequestOptions.
	// ReturnDiagnosticInfo — the push-mode counterpart of
	// Result.DiagnosticInfo. Most useful alongside an E_ code.
	DiagnosticInfo string
}

// RateRequest is one item's requested sampling rate, for
// SamplingRateReviser.ReviseSamplingRates. The backend may keep or change it.
type RateRequest struct {
	Ref ItemRef
	// RequestedSamplingRate is the rate the client asks for, but no shorter
	// than server.Config.MinSamplingRate, and the one it gets unless
	// ReviseSamplingRates says otherwise.
	//
	// Zero is not a missing one. It "indicates that the server should use
	// the fastest practical rate" (§2.5.3, p.15), which the backend knows
	// best: return the shortest interval at which sampling this item makes
	// sense. A backend with no opinion on it gets MinSamplingRate, 100 ms by
	// default, and so does one without a SamplingRateReviser. Expect 0 often:
	// some clients send it when their user has set no rate.
	RequestedSamplingRate time.Duration
	// Default says that the client named no rate at all.
	// RequestedSamplingRate then is the server's own default, and any other
	// rate is as good an answer.
	Default bool
}

// SamplingRateReviser is an OPTIONAL enhancement of Reader, detected via a
// type assertion (reader.(SamplingRateReviser)) — the same idiom as
// ChangeNotifier, and for the same reason: it is an enhanced-Reader
// capability, not an independent operation.
//
// Implement it when the data source cannot honor arbitrary sampling
// rates. Without it, Subscribe's RevisedSamplingRate is always exactly
// what the client asked for, which for a device with a fixed scan cycle
// is a promise the server cannot keep: a client requesting 50 ms against
// a 1-second PLC cycle was told 50 ms and then served at 1 second, with
// no way to find out. RevisedSamplingRate and S_UNSUPPORTEDRATE exist in
// the specification precisely for that conversation (§3.5.2), and a
// backend is the only party that knows the answer.
type SamplingRateReviser interface {
	// ReviseSamplingRates returns one rate per item in reqs, in the same
	// order (len(result) == len(reqs) always): the rate this backend will
	// actually achieve for that item.
	//
	// The client gets the returned rate as that item's RevisedSamplingRate.
	// If it asked for another one, S_UNSUPPORTEDRATE goes with it — a
	// success code, so the item is still subscribed and still carries
	// values. A client that asked for the fastest rate, or named none, gets
	// what it asked for either way. A returned zero (or negative) means "no
	// opinion": the requested rate stands.
	//
	// A non-nil error abandons revision for the whole request — every item
	// keeps its requested rate — rather than failing the Subscribe: an
	// unavailable rate negotiation is a worse reason to refuse a
	// subscription than to serve it at the rate the client named.
	//
	// The backend must not change the slice it has returned. reqs is the
	// backend's to keep or change.
	ReviseSamplingRates(ctx context.Context, reqs []RateRequest) ([]time.Duration, error)
}

// ChangeNotifier is an OPTIONAL enhancement of Reader, detected via a
// type assertion (reader.(ChangeNotifier)) rather than a separate
// Backend field — the same idiom as http.Flusher/http.Hijacker off
// http.ResponseWriter, since it is inherently an enhanced-Reader
// capability rather than an independent operation. A backend without it
// is polled instead (the subscription manager calls Reader.Read on a
// schedule).
//
// The server reads the items itself after WatchItems, and repeats that until
// each of them has been read or has had an event in order. It reads an item
// again after an event of it that came late, as ChangeEvent says, which also
// says what Read owes the events. For these reads an item is treated like a
// polled one: one that fails is read again at its sampling rate,
// and one that keeps a Read from returning is read by itself, less often the
// longer that lasts.
type ChangeNotifier interface {
	// WatchItems is called once per OPC subscription's item set. The
	// backend pushes on the returned channel and must close it when ctx
	// is done or it gives up (the subscription manager also selects on
	// ctx directly as a belt-and-suspenders measure).
	//
	// items is the backend's to keep or change, for as long as it watches.
	// See ChangeEvent for what it sends.
	WatchItems(ctx context.Context, items []WatchRequest) (<-chan ChangeEvent, error)
}

// Error is an error that says what the client is told. Return it from
// a backend method, as it is or wrapped, if the whole call failed for a
// reason the specification or the vendor has a code for:
//
//	return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemName}
//
// The client gets a SOAP fault with Code and a text of the server's, never
// Err, which goes to the server's log alone. Any other error becomes
// E_TIMEDOUT if it is context.DeadlineExceeded, and otherwise E_FAIL. The
// server sends the code of whichever method returned it, without asking
// whether it fits the operation.
//
// Not every failed call is a fault. An error of Read when the server polls the
// items of a subscription becomes their ResultID. A Read or Write that fails
// after the RequestDeadline of the request has passed gives its items
// E_TIMEDOUT instead. If the Read after a Write with ReturnValuesOnReply fails,
// the Write has succeeded and the reply lacks the values; if the GetProperties
// for the engineering unit ranges of a Deadband fails, the Deadband is ignored.
// If a Read of watched items, which the server makes after WatchItems and after
// an event that came late, fails, the items keep what they have, and it is made
// again. If GetStatus fails at the end of a SubscriptionPolledRefresh that was
// held, the reply is a normal one with the server state of the time the request
// arrived. An error of WatchItems or ReviseSamplingRates does not reach the
// client.
//
// The specification names these codes for the faults of the operations,
// besides E_FAIL and E_OUTOFMEMORY, which fit all of them. E_SERVERSTATE and
// E_TIMEDOUT fit every method but GetStatus, for which it names no other
// (§3.2.2). The server asks for the status before any operation, so an error
// of GetStatus is the fault of whatever the client asked for. To say that the
// server cannot work, return ServerStatus.State instead of an error. And:
//
//   - Browse (§3.8.2, p.74): E_INVALIDCONTINUATIONPOINT, E_INVALIDFILTER,
//     E_INVALIDITEMNAME, E_INVALIDITEMPATH, E_UNKNOWNITEMNAME,
//     E_UNKNOWNITEMPATH.
//   - GetProperties, Read, Write: none. What is wrong with one item belongs
//     in that item's Result.ResultID; an error would take the results of
//     all others away.
type Error struct {
	// Code is a critical code, one of xmlda's or the vendor's own, which
	// "must be qualified with a vendor-specific namespace" (§3.1.9, p.38)
	// and begins with "E_" as well. If it is missing or does not begin so,
	// the client gets E_FAIL: an error has no value that an S_ code could be
	// about. S_ codes go into Result.ResultID, Property.ResultID or
	// ChangeEvent.ResultID, next to the value.
	Code xmlda.ErrorCode
	// Err is the cause. It may be nil.
	Err error
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Err == nil {
		return "backend: " + ErrorCodeFor(e).Local
	}
	return e.Err.Error()
}

// Unwrap supports errors.Is/errors.As against the wrapped error.
func (e *Error) Unwrap() error { return e.Err }

// ErrorCodeFor maps an error from a backend call to the xmlda.ErrorCode it is
// reported as (ADR-013); Error says how. It is the single mapping used
// both for whole-operation SOAP faults (server layer) and for the per-item
// ResultID of an asynchronously-failing subscribed item (subscription
// layer), so the two can never drift apart.
func ErrorCodeFor(err error) xmlda.ErrorCode {
	var be *Error
	switch {
	case errors.As(err, &be):
		if be.Code.IsError() {
			return be.Code
		}
	case errors.Is(err, context.DeadlineExceeded):
		return xmlda.ErrTimedOut
	}
	return xmlda.ErrFail
}

// Backend composes the capabilities an application's data source
// implements. Status and Reader are required; Writer, Browser, and
// Properties are nil-able — their absence is a normal, well-defined
// feature-detection signal (e.g. a nil Writer means read-only), not an
// error condition callers must special-case beyond a nil check.
//
// Their methods are called from several goroutines, also the same method, and
// at once. server.Config.MaxConcurrentBackendCalls bounds how many calls are
// inside them at a time; with 1 they come one after the other. The package
// comment says who may change what is passed between them and the server.
type Backend struct {
	Status     StatusProvider
	Reader     Reader
	Writer     Writer
	Browser    Browser
	Properties PropertyReader
}

// Validate reports an error if Backend is missing a required capability
// (Status or Reader). Call this once at server construction time so a
// misconfigured backend fails fast, rather than panicking or behaving
// unpredictably at request time.
func (b Backend) Validate() error {
	if b.Status == nil {
		return ErrMissingStatus
	}
	if b.Reader == nil {
		return ErrMissingReader
	}
	return nil
}
