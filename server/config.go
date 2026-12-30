package server

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/dernate/gopcxmlda-server/internal/subscription"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Config holds every tunable limit and policy for a Handler/Server. The
// specification defines no numeric limits at all (REQ-LIMITS-001); every
// field below is an implementation default, not a specification
// requirement — see ADR-020.
//
// A field left at zero takes its built-in default, so Config{} is a safe
// configuration. A negative value switches a limit off, but only where the
// field says so; elsewhere New and NewServer refuse it, as they do settings
// that contradict each other, with an error naming the fields.
type Config struct {
	// MaxItemsPerRequest bounds how many items a single Read/Write/
	// Subscribe/GetProperties request may carry. Zero (the Go zero value)
	// applies the built-in default (1000); a negative value explicitly
	// requests no limit — see checkItemCount.
	MaxItemsPerRequest int
	// MaxItemsPerSubscription bounds how many items one subscription may
	// hold. Zero applies the built-in default (1000, or
	// MaxTotalSubscribedItems if that is less); a negative value
	// explicitly requests no limit — see checkSubscriptionItemCount.
	MaxItemsPerSubscription int
	// MaxConcurrentSubscriptions bounds how many subscriptions may exist
	// at once across the whole server. Zero applies the built-in default
	// (10000); a negative value explicitly requests no limit.
	MaxConcurrentSubscriptions int
	// MaxRequestBodyBytes bounds the size of an incoming HTTP request
	// body, enforced via http.MaxBytesReader before any XML parsing, and
	// again of the document decoded from it, which is larger if it came in
	// another encoding than UTF-8. A larger request is answered with an
	// E_OUTOFMEMORY fault. Zero applies the built-in default
	// (4 MiB, some thirty times a Write of MaxItemsPerRequest scalars); it
	// cannot be switched off.
	MaxRequestBodyBytes int64
	// MaxIdentifierLength bounds, in bytes, each string a client sends
	// that the server stores, passes to the backend as an identifier, or
	// repeats in its reply: ItemPath, ItemName, ClientItemHandle,
	// ClientRequestHandle, LocaleID, ReqType, property names and the type
	// names a written <Value> refers to. A qualified name counts as two
	// strings, its local name and its namespace URI.
	//
	// MaxRequestBodyBytes does not cover this. An ItemPath given once on
	// <ItemList> is inherited by every item and, with ReturnItemPath, sent
	// back once per item, so a 121 KB Read produced a 500 MB response; and
	// a subscription keeps each item's strings for as long as it lives.
	//
	// An over-long string belonging to one item fails that item
	// (E_INVALIDITEMNAME, E_INVALIDITEMPATH, E_BADTYPE for a type, or
	// E_OUTOFMEMORY for its ClientItemHandle); one belonging to the whole
	// request fails the request (E_OUTOFMEMORY). Every namespace URI
	// counts as the latter wherever it is declared, whether it is used or
	// not; those of SOAP, XML Schema and OPC XML-DA itself are exempt.
	//
	// Not limited here, but only by MaxRequestBodyBytes: the content of a
	// <Value>; a ServerSubHandle or ContinuationPoint, since one this
	// server did not issue is invalid whatever its length; and Browse's
	// ElementNameFilter and VendorFilter, which reach the backend as sent
	// and are neither stored nor repeated.
	//
	// Zero applies the built-in default (1024); a negative value
	// explicitly requests no limit, neither on namespace URIs nor on the
	// rest. That is for trusted clients only. What one request can make of
	// this server's memory stays bounded by the other limits: its strings
	// are held once however often it uses them, so by MaxRequestBodyBytes;
	// diagnostic texts shorten a namespace; and what a reply repeats counts
	// towards MaxResponseBytes and MaxBufferedBytes. Time is not bounded by
	// a setting. A Read or Write goes through such a string a few times and
	// not once for each use: of the Writes of 4 MiB that were tried, with
	// 900 items or an array of 20,000 values of a type whose namespace fills
	// the rest, each took 0.5 to 0.9 seconds. A Subscribe does go through
	// the ReqType of an item if the one before has a different one: with
	// 20,000 items, which the default limits do not allow, and types that
	// take turns, that can be 14 seconds. What the backend does with it is
	// another matter. What a subscription keeps of its request can reach
	// MaxRequestBodyBytes for each of MaxConcurrentSubscriptions.
	MaxIdentifierLength int
	// MaxResponseBytes bounds the size of an encoded response, enforced
	// while it is being encoded into memory: a reply that would exceed it
	// is abandoned at that point, logged, and answered with an
	// E_OUTOFMEMORY fault.
	//
	// It is the backstop for everything the other limits do not describe,
	// above all what the backend contributes — large arrays, long
	// diagnostic texts, many properties on many elements. It applies after
	// the operation has run, so set it well above the largest reply the
	// deployment legitimately produces. A Write is refused before anything
	// is written if its results alone would exceed the limit; if the values
	// it is to return do, it is answered without them. A
	// SubscriptionPolledRefresh over the limit is first reduced by leaving out
	// the oldest changes, down to the latest value of each item, with
	// DataBufferOverflow set. What does not fit even so comes with the next
	// refresh, and a value over the limit on its own is replaced by the result
	// code E_OUTOFMEMORY for its item, once. The fault is left for a limit too
	// small for the items without their values, and loses no change. Zero applies the
	// built-in default (32 MiB); a negative value explicitly requests no
	// limit, which New accepts only if MaxBufferedBytes is negative too:
	// every response counts towards that.
	MaxResponseBytes int64
	// MaxBufferedBytes bounds the memory all requests in flight take
	// together for their bodies and responses. MaxRequestBodyBytes and
	// MaxResponseBytes bound a single one, and MaxConcurrentRequests times
	// those is 36 GiB by default.
	//
	// Counted are the received body, an estimate of what decoding it takes
	// (by the number of elements and attributes; up to some thirty times
	// its size), and the encoded response until the client has accepted it.
	// It is reserved as it grows, not when a request arrives. A request
	// that would exceed the budget is answered with an E_OUTOFMEMORY fault,
	// a warning in the log and the error cause "memory_budget"; the client
	// can repeat it later. One that would exceed it on an idle server is
	// refused for good, with the cause "request_too_large". A Write is
	// refused before anything is written if there is no room for its
	// results; if there is none for the values it is to return, it is
	// carried out and answered without them. A SubscriptionPolledRefresh
	// that is to be repeated keeps its changes for then.
	//
	// The first 128 KiB of each request are free, so that small ones are
	// served even while large ones use up the budget: GetStatus, a poll
	// with few changes, a Read of 100 items that have a name and a handle,
	// or of 50 with every attribute there is. Larger ones are refused in
	// that time. The bound is therefore this value plus
	// MaxConcurrentRequests times 128 KiB.
	//
	// That time can be long. A client may take its reply as slowly as
	// ResponseWriteTimeout allows, 17 minutes for 32 MiB, and by default
	// eight such replies use up the budget. Where not every client is
	// trusted to read swiftly, lower MaxResponseBytes: it bounds both how
	// much one of them holds and for how long.
	//
	// Not counted is what cannot be seen from here: values the backend
	// holds or returns, subscriptions (see MaxTotalSubscribedItems and
	// MaxTotalBufferedSamples), and connection buffers. The garbage
	// collector also lets the heap grow to about twice what is in use,
	// unless GOMEMLIMIT is set.
	//
	// Zero applies the built-in default: 256 MiB, or, if that is more,
	// what one request at both of the limits above takes. It is meant for
	// a machine or container with 1 GiB of memory: 256 MiB plus 128 MiB of
	// allowances, twice for the garbage collector, leaves a quarter for the
	// rest. It still has room for seven responses of the maximum size at
	// once. A negative value explicitly requests no limit. A value too
	// small for a single request at those limits is refused.
	MaxBufferedBytes int64
	// MaxElementDepth bounds how deeply a request document may nest its
	// elements, checked on the first tokenizer pass — before any protocol
	// limit, all of which apply only after a full decode.
	//
	// It is the companion MaxRequestBodyBytes needs: that field bounds the
	// input, this one bounds what the input costs. Nesting is charged
	// super-linearly in encoding/xml's own bookkeeping, so a body of
	// nothing but nested start tags turns 4 MiB into roughly 128 MiB of
	// live heap and a second of CPU per request. Zero applies the built-in
	// default (64 — the deepest conforming shape in the schema is seven
	// levels); a negative value explicitly requests no limit.
	MaxElementDepth int
	// MaxConcurrentPolledRefresh bounds how many SubscriptionPolledRefresh
	// calls may be in flight at once, as a sub-budget of
	// MaxConcurrentRequests.
	//
	// The two operation classes have nothing in common but the semaphore
	// they used to share: a Read passes through in milliseconds, while a
	// long poll legitimately holds its slot for up to
	// MaxPolledRefreshWait. Without a separate budget, enough concurrent
	// long polls have every other client's Read, Write and GetStatus
	// refused for minutes at a time — and with no authentication in
	// front of the server, "enough" is whatever one client chooses to
	// open. Zero applies the built-in default (three quarters of the
	// effective MaxConcurrentRequests, leaving a quarter that short
	// operations can always reach; no limit if MaxConcurrentRequests has
	// none); a negative value explicitly requests no separate limit.
	//
	// It has to be below MaxConcurrentRequests, so that a slot is left for
	// the other operations. New refuses anything else, a
	// MaxConcurrentRequests of 1 included, unless this field is negative.
	MaxConcurrentPolledRefresh int
	// BackendTimeout bounds how long the server waits for a backend call, also
	// for a backend that ignores its context. It ends the waiting, not the
	// call: the call runs on a goroutine of its own, which Go cannot stop, and
	// is left behind. Its context is cancelled then, so a backend that honours
	// it leaves nothing behind. A context deadline alone is only a request to
	// stop, and a call blocked in a device library would hold its request, and
	// the request's MaxConcurrentRequests slot, for as long as it blocks.
	//
	// The calls a request makes (Read, Write, Browse, GetProperties,
	// GetStatus, and those of Subscribe) are given up after BackendTimeout or
	// when the request's context ends, whichever comes first: after
	// RequestTimeout, at its RequestDeadline, or when the client is gone.
	// With the default it is therefore the request that ends the waiting;
	// only a value below RequestTimeout gives up sooner. Subscribe's
	// GetProperties for the ranges of deadbands is given up earlier still,
	// after 2 seconds, or a quarter of the time the request has left if that
	// is less. The reads of polling and WatchItems get PollTimeout, or
	// BackendTimeout if that is less.
	//
	// The server state that operations other than GetStatus need is, while
	// StatusCacheTTL is not negative, fetched apart from any request:
	// BackendTimeout ends that fetch, and each request stops waiting for it
	// when its own context ends. With a negative StatusCacheTTL there is no
	// such fetch: every operation calls GetStatus for itself, like the calls
	// above.
	//
	// Zero applies the built-in default (RequestTimeout plus 5 seconds). With
	// a negative value the calls of Read, Write, Browse, GetProperties and
	// GetStatus are waited for until they return, whatever their context
	// says, and so is the fetch of the state; Subscribe still gives its calls
	// up with the request, and polling after PollTimeout. If StatusCacheTTL is
	// negative as well, nothing bounds the GetStatus before an operation, and a
	// GetStatus that does not return holds that request, and its
	// MaxConcurrentRequests slot, for ever.
	//
	// How many calls left behind by polling and Subscribe there can be,
	// MaxConcurrentPolls says. Those of Read, Write, Browse, GetProperties and
	// GetStatus that requests leave behind have no limit. Nor have those of the
	// fetch of the state: while GetStatus ignores its context and does not
	// return, requests leave behind one more for each BackendTimeout.
	BackendTimeout time.Duration
	// RequestTimeout bounds the processing of every operation except
	// SubscriptionPolledRefresh, from the request having been read to its
	// reply being assembled. Zero applies the built-in default (30s, within
	// the time most clients wait themselves); it cannot be switched off.
	RequestTimeout time.Duration
	// MaxPolledRefreshWait caps the client-requested Hold+Wait duration
	// for SubscriptionPolledRefresh. Zero applies the built-in default
	// (120s); it cannot be switched off.
	//
	// The cap departs from the specification: without a change, "the server
	// will not respond to the client refresh request until the sum of
	// Holdtime and Waittime has elapsed" (§2.5.2, p.14). That page also warns
	// the client that values that are too large may result in transport
	// errors, and E_INVALIDHOLDTIME, "the hold time is too long (determined by
	// server)" (§3.1.9, p.37), lets a server have a limit of its own for
	// HoldTime, see StrictHoldTime. The specification names none.
	//
	// It needs no relation to the timeouts below: none of them runs while a
	// poll waits.
	MaxPolledRefreshWait time.Duration
	// MaxConcurrentPolls bounds how many reads for polled subscriptions, and
	// of watched items (backend.ChangeNotifier), run at once, across all of
	// them (for the subscription engine). Zero applies the built-in default
	// (32); it cannot be switched off.
	//
	// While reads run into their timeout, up to three times as many run at
	// once. So for a device that takes n requests at once, polls stay
	// within that with n/3, rounded down, if n is 3 or more. For n = 1 or 2,
	// set 1, not 0; that still allows 3 at once while something hangs.
	// Reads that a backend goes on with after their context has ended come
	// on top of all this: up to 24 for one subscription, and 4096 or 128
	// times this number, whichever is more, altogether.
	//
	// This is about polls only. Calls made for Subscribe, Read, Write,
	// Browse and GetProperties are bounded by MaxConcurrentRequests, as long
	// as the request waits for them, and that has to leave room for every
	// waiting SubscriptionPolledRefresh. Of those that a backend goes on with
	// after that, Subscribe can leave 1024 reads behind, as many calls for
	// sampling rates and watches, and 128 for the engineering unit ranges that
	// a Deadband needs; what the others leave has no limit.
	//
	// To limit all calls to a device together, set MaxConcurrentBackendCalls.
	MaxConcurrentPolls int
	// MaxConcurrentBackendCalls bounds how many calls of the backend are inside
	// it at the same time, of all methods together: GetStatus, Read, Write,
	// Browse, GetProperties, ReviseSamplingRates and WatchItems, whether a
	// request makes them or a subscription. Of WatchItems it is the call that
	// counts, not the watch or its events. It holds for one Handler: two over
	// one device have a bound each. 1 is the setting for a device that takes
	// one request at a time, together with the settings below.
	//
	// A call keeps its slot until the method has returned, also if the server
	// has given it up by then: at a timeout, or with its request or
	// subscription gone. A method that does not return therefore keeps its
	// slot for ever, and with a bound of 1 nothing is called any more.
	//
	// A call that finds no slot free waits, in the order of coming. The wait
	// counts against the time the call has, and one that gets no slot in that
	// time ends as if the backend had not answered in it, E_TIMEDOUT for the
	// most; the method is not called for it. The log says so, of a poll that
	// keeps failing once, and of the reads of watched items, which are tried
	// again, in a warning that is summed up while it repeats; not necessarily
	// where it was the client that ended the wait, by its RequestDeadline or
	// by hanging up, nor for the server state at the end of a long poll, which
	// then is that of its receipt. The times a call can run out of, and what
	// is lost then:
	//
	//   - BackendTimeout, for every call a request makes: the request fails, or,
	//     for the values read back after a Write, is answered without them. A
	//     Write that was not made says that nothing was written. A Subscribe
	//     does without what it can: it keeps the requested sampling rates, and
	//     without WatchItems polls the subscription for as long as it exists.
	//   - the request's deadline (RequestTimeout or RequestDeadline), likewise;
	//     nothing is left for the calls after the one that ran into it.
	//   - PollTimeout, or BackendTimeout if that is less, for polls and
	//     WatchItems: the items of a poll report E_TIMEDOUT until a later one
	//     gets through, without being taken for items that hang. The reads of
	//     watched items (backend.ChangeNotifier) are polls here, save that
	//     their items keep what the watch has said of them.
	//   - 2 seconds, or a quarter of the time the request has left if that is
	//     less, for the engineering unit ranges a Deadband needs, so that a
	//     Subscribe is not held up by something it can do without: the
	//     deadbands are ignored for as long as the subscription exists, with a
	//     warning in the log. Of many such subscriptions within an hour the
	//     warnings name the first eleven, and a later line has the count of the
	//     others. With many polls ahead in the queue this is the first to run
	//     out.
	//
	// Shutdown and BeginShutdown end all waiting; from then on a call that
	// finds no slot free fails at once.
	//
	// Zero, the default, sets no bound, and so does a negative value;
	// WithDefaults makes a zero -1.
	//
	// The other limits hold as well, and the tighter one applies.
	// MaxConcurrentRequests counts requests, those waiting here included, and
	// MaxConcurrentPolls the reads of polling and of watched items, those
	// waiting here included.
	//
	// With a small bound, one slow call delays every other, and there is no
	// priority: a client's call waits behind about MaxConcurrentPolls polls,
	// and a Read waits twice, for the state and for the values. An item that
	// does not answer keeps the slot of its poll for PollTimeout, again and
	// again, which at the defaults, 30 s like RequestTimeout, can make every
	// client's Read fail. So with a bound of 1 set MaxConcurrentPolls to 1,
	// and PollTimeout to little more than the device's slowest answer, well
	// below half of RequestTimeout. BackendTimeout includes the wait behind a
	// poll, so keep it well above PollTimeout, at least twice as long; the
	// default will do. The price of a short PollTimeout is that WatchItems,
	// which has no more time than that to get a slot, is more often not
	// called, and its subscription is polled. The backend should give up as
	// soon as its context ends, but return only when the device can take the
	// next request.
	MaxConcurrentBackendCalls int
	// ReapInterval is how often abandoned subscriptions are looked for,
	// and ReapGraceMultiplier how many times its SubscriptionPingRate a
	// subscription may go without a poll before it counts as one
	// (for the subscription engine). Zero applies the built-in
	// defaults (10s, and 2 so that one late poll costs nothing). Neither
	// can be switched off, and a multiplier below 1 is refused: it would
	// end subscriptions whose clients poll on time.
	ReapInterval        time.Duration
	ReapGraceMultiplier float64
	// DefaultSubscriptionPingRate is substituted when a client sends
	// SubscriptionPingRate=0 (for the subscription engine). Zero
	// applies the built-in default (60s); a negative value is refused.
	DefaultSubscriptionPingRate time.Duration
	// DefaultSamplingRate is the sampling rate of an item for which the
	// client names none (for the subscription engine). Zero applies the
	// built-in default (1s); a negative value is refused.
	DefaultSamplingRate time.Duration
	// MinSamplingRate is the shortest sampling interval an item gets
	// (for the subscription engine). A client that asks for a shorter
	// one, down to 1 ms by the protocol, is told S_UNSUPPORTEDRATE and this
	// one as the RevisedSamplingRate. It is also what "the fastest practical
	// rate", a request for 0, comes to unless the backend knows better, see
	// backend.SamplingRateReviser. Some clients send that 0 when their user has
	// set no rate, gopcxmlda v1.4.0 for every item. With a backend that is not
	// a SamplingRateReviser each of these items is read at this rate, ten times
	// a second by default. If that is too much for the data source, set this,
	// or have the backend say what is practical.
	//
	// Zero applies the built-in default (100ms, or DefaultSamplingRate if
	// that is shorter). A negative value explicitly requests no limit; a
	// request for the fastest rate then gets DefaultSamplingRate.
	MinSamplingRate time.Duration
	// MaxSubscriptionPingRate is the longest SubscriptionPingRate that is
	// honored (for the subscription engine). That is how long a client
	// may stay away before its subscription counts as abandoned, times
	// ReapGraceMultiplier. The client chooses it, up to 24 days by the
	// protocol, and until then a client that is gone for good holds its share
	// of MaxConcurrentSubscriptions and has its items polled.
	//
	// The specification allows a server to look for the client more often
	// than asked (§3.5.1, p.57) but has no way to tell it so. A client that
	// polls less often than this finds its subscription gone. Zero applies
	// the built-in default (24h, or DefaultSubscriptionPingRate if that is
	// longer); a negative value explicitly requests no limit.
	MaxSubscriptionPingRate time.Duration
	// MaxBufferedSamplesPerItem bounds per-item buffered changes
	// (for the subscription engine). Zero applies the built-in default
	// (100); it cannot be switched off.
	MaxBufferedSamplesPerItem int
	// PollTimeout bounds each backend.Reader.Read call for a subscription, of
	// polling or of watched items (for the subscription engine). Zero applies
	// the built-in default (30s, like RequestTimeout); it cannot be switched
	// off.
	PollTimeout time.Duration
	// MaxBrowseElements bounds how many elements one Browse response may
	// carry. It is both a clamp on the client's own MaxElementsReturned
	// and a ceiling enforced on the backend's answer: Browse is the only
	// operation whose result size the client may leave unbounded
	// (MaxElementsReturned=0 means "no limit"), and the whole response is
	// assembled in memory before anything is written. A truncated result
	// is reported with MoreElements=true, so a client can page through it
	// normally. A Browse naming more properties than the specification
	// defines (17) gets proportionally smaller pages, so that elements
	// times properties stays within what a full page of standard
	// properties amounts to. Zero applies the built-in default (5000); a
	// negative value explicitly requests no limit.
	MaxBrowseElements int
	// MaxTotalSubscribedItems bounds the number of subscribed items across
	// all subscriptions at once. Without it, MaxConcurrentSubscriptions
	// and MaxItemsPerSubscription multiply: the per-axis defaults alone
	// permit ten million live items, each holding its own last sample.
	// Zero applies the built-in default (200000); a negative value
	// explicitly requests no limit.
	MaxTotalSubscribedItems int
	// MaxTotalBufferedSamples bounds how many buffered (undelivered)
	// samples may be held across every subscribed item at once — the third
	// axis of the same multiplication MaxTotalSubscribedItems addresses.
	//
	// MaxTotalSubscribedItems (200000) and MaxBufferedSamplesPerItem (100)
	// together permit twenty million buffered entries, each holding a full
	// xmlda.Value; the per-item cap says nothing about the total. When the
	// budget is exhausted, a buffering item falls back to retaining only
	// its Latest Changed Value (which REQ-SUBSCRIPTION-007 preserves
	// regardless) and the next reply sets DataBufferOverflow, so the loss
	// is reported rather than silent. Zero applies the built-in default
	// (1000000); a negative value explicitly requests no limit.
	MaxTotalBufferedSamples int

	// MaxConcurrentRequests bounds how many requests may be in flight at
	// once across the whole server; a request arriving when the limit is
	// reached is rejected with an E_OUTOFMEMORY fault rather than queued.
	//
	// Every other limit here is per request or per subscription, and none
	// of them bounds concurrency. A SubscriptionPolledRefresh legitimately
	// holds its handler goroutine, its TCP connection and its response
	// buffer for up to MaxPolledRefreshWait, so without this a client can
	// pin an unbounded number of them at once — the cheapest way to
	// exhaust a server that is otherwise carefully bounded everywhere
	// else. Zero applies the built-in default (1024); a negative value
	// explicitly requests no limit.
	//
	// Size it above the number of concurrent long-polls the deployment
	// expects, not to its request rate: short operations pass through in
	// milliseconds and barely occupy a slot.
	MaxConcurrentRequests int

	// ContinuationPointTTL is how long a Browse continuation point this
	// server issued remains usable. Zero applies the built-in default
	// (10 minutes); a negative value means the token never expires on its
	// own (it still stops working when the process restarts, since the key
	// that authenticates it is generated per Handler — see
	// continuation.go).
	ContinuationPointTTL time.Duration

	// StrictHoldTime rejects a SubscriptionPolledRefresh whose HoldTime is
	// further out than MaxPolledRefreshWait with an E_INVALIDHOLDTIME
	// fault, instead of the default behavior of clamping the hold to that
	// ceiling and answering normally.
	//
	// Clamping is the default because the specification names no longest
	// HoldTime, so that a client cannot know this ceiling: one that asks for
	// more would fault on every single poll and never receive its
	// subscription's data at all. The client is not told that its hold was
	// shortened. Set this only when that is the worse failure.
	StrictHoldTime bool

	// RequiresFault decides whether an operation must be rejected with a
	// whole-operation fault given the server's current state, before any
	// backend call is made (REQ-SERVER-002). nil applies
	// DefaultRequiresFault, this library's own reading of §2.6.
	//
	// It is a hook because the reading is a policy, not a protocol
	// constant, and the specification's serverState descriptions leave
	// room: DefaultRequiresFault lets SubscriptionPolledRefresh through
	// under "suspended", and treats "commFault" and "test" as fully
	// operational — all defensible, none obligatory. An operator who
	// wants writes blocked while the data source is unreachable, say,
	// needs to be able to say so without forking the library.
	RequiresFault func(op string, state xmlda.ServerState) (bool, xmlda.ErrorCode)

	// ReadOnly, if true, globally disables Write regardless of whether
	// the backend supplies a Writer — the specification's own
	// recommended policy hook (REQ-SECURITY-002, §2.8).
	ReadOnly bool

	// AllowedOrigins lists the web origins, as "scheme://host[:port]",
	// whose pages may use this server from a browser. None are allowed by
	// default.
	//
	// Without this check, any page opened on a machine that can reach the
	// server could make the browser send it a Write. Requests that say they
	// come from another origin (by the Sec-Fetch-Site or Origin header, see
	// http.CrossOriginProtection) are therefore answered with 403 before
	// they are read. OPC clients send neither header and are not affected.
	// Nor is a page served under the same host and port as this server,
	// unless a proxy in front changes the Host header: then its origin has
	// to be listed here. Pages of a listed origin may also read the replies
	// (CORS), though without cookies or other browser-held credentials.
	//
	// Each origin is listed in full; New refuses wildcards.
	AllowedOrigins []string
	// AllowedHosts lists the host names and addresses clients may address
	// this server by, each as "host", for any port, or "host:port", where
	// ports 80 and 443 also stand for a Host header without one. A request
	// with another Host header is answered with 403. Empty, the default,
	// accepts any, because the names a server is reached by are not known
	// to it and OPC clients often use its IP address. New refuses
	// wildcards.
	//
	// Set it where browsers can reach a server that has no authentication:
	// an attacker can let a name of their own resolve to this server's
	// address (DNS rebinding), which makes their page one of the same
	// origin, and AllowedOrigins does not stop it.
	AllowedHosts []string

	// ErrorText supplies the human-readable text for a result code, in the
	// response's Errors list and in SOAP faults. It receives the code and
	// the locale the server resolved for the request (the default one for a
	// request that cannot be read). That is "" for the invariant locale, and
	// "und", the language tag for "undetermined", as long as the backend has
	// not named its locales. It should return
	// xmlda.StandardErrorText, or "", for codes it does not handle. That
	// text is in English, whatever locale the response names, so a server
	// that lists other SupportedLocaleIDs needs this function; a locale it
	// has no text for is logged once.
	//
	// The specification asks for exactly this (§2.6: "The XML-DA server
	// should also return the error text for the LocaleID specified in the
	// request"), and it is also the only way to give a vendor result code
	// a text that says what it means — the built-in one just repeats the
	// code.
	//
	// It is called while the request is being answered and holds its slot,
	// possibly several times and concurrently with other requests. It is
	// not called for a request refused by MaxConcurrentRequests or
	// MaxConcurrentPolledRefresh, whose fault has a fixed English text. If
	// it panics, that is logged and the built-in text used.
	//
	// nil keeps the built-in behavior: xmlda.StandardErrorText, English,
	// locale-independent.
	ErrorText func(code xmlda.ErrorCode, locale string) string

	// StatusCacheTTL is how long the ServerStatus fetched for a request's
	// state check (REQ-SERVER-002 evaluates RequiresFault before
	// every operation) may be reused across requests. Without it every
	// single request — Read, Write, Cancel, all of them — costs one extra
	// backend GetStatus call, which for a backend that reaches a device to
	// answer it doubles the load and adds its latency to every operation.
	//
	// ServerState does not change on a millisecond scale, so a short TTL
	// costs nothing in correctness. GetStatus's own response is never
	// served from this cache: that operation always re-fetches, so a
	// client explicitly asking for the status still gets a live answer.
	// Zero applies the built-in default (250ms). A negative value disables
	// caching: every operation calls GetStatus itself, bounded by
	// BackendTimeout and the request's context. With a negative BackendTimeout
	// as well, nothing bounds that call, and a GetStatus that does not return
	// holds the request and its MaxConcurrentRequests slot for ever.
	StatusCacheTTL time.Duration

	// BodyReadTimeout bounds how long the Handler waits for a request's
	// body, and with it how long a slow or stalled sender can occupy one
	// of the MaxConcurrentRequests slots. When it elapses the client gets
	// a 408 and the connection is closed.
	//
	// A request passes through up to four phases, each with a bound of
	// its own, because a slot is held through all of them:
	//
	//   - headers: ReadHeaderTimeout (no slot is held yet)
	//   - body: BodyReadTimeout
	//   - processing: RequestTimeout and BackendTimeout, or, for a
	//     SubscriptionPolledRefresh, MaxPolledRefreshWait
	//   - response: ResponseWriteTimeout
	//
	// The body and response deadlines are set by the Handler itself, on
	// the connection and only for their own phase. They therefore also
	// work when the Handler is mounted in an application's own
	// http.Server, and neither shortens a long poll. This one replaces the
	// server's ReadTimeout once the Handler is running. Both need a
	// ResponseWriter that http.ResponseController can set deadlines on: a
	// middleware wrapping it must provide Unwrap, or they have no effect.
	//
	// These bounds limit what one request costs, not how many a client may
	// open: against someone who keeps opening connections, a per-client
	// limit has to be enforced in front of this server.
	//
	// Raise it together with MaxRequestBodyBytes, or for clients on very
	// slow links. Zero applies the built-in default (30s); a negative
	// value sets no deadline.
	BodyReadTimeout time.Duration
	// ResponseWriteTimeout bounds how long a client may take none of its
	// response before it is disconnected and its slot is free again. It
	// counts from the response's first byte rather than from the start of
	// the request — which is what lets it apply to a long poll's response
	// without limiting the poll. A response cut short is logged as a
	// warning and counted as the request error "response_not_sent". See
	// BodyReadTimeout for how it relates to the other timeouts.
	//
	// In detail, for a Server:
	//
	//   - A client that takes nothing is disconnected about half a second
	//     after this timeout, whatever the size of the response; with TLS
	//     it can be five seconds more, which the attempt to say so takes.
	//   - A client that reads steadily gets all of it if it reads at least
	//     32 KiB per second and at least 960 KiB per timeout. At the
	//     default the two are the same; with a timeout of 10 seconds it
	//     takes 96 KiB per second. The second condition is there because
	//     the server cannot see what a client reads, only that there is
	//     room for more, and that shows in steps of some hundred KiB. A
	//     client that sets itself a receive buffer of many megabytes makes
	//     them larger.
	//   - No client gets longer than this timeout plus the response's size
	//     at 32 KiB per second: 46 seconds for half a megabyte, 17 minutes
	//     for the default MaxResponseBytes.
	//
	// The second point depends on the send buffer of the connection, which
	// Server sets to 64 KiB. An application that mounts the Handler in an
	// http.Server of its own should do the same in http.Server.ConnContext
	// (net.TCPConn.SetWriteBuffer). With the buffer Linux chooses, of up to
	// 4 MiB, a client needs more than twice the rate.
	//
	// All of this is about HTTP/1.1, the only version Server speaks. Over
	// HTTP/2 this timeout does not free the slots of a client that has
	// stopped reading its connection: net/http ends the response, but then
	// waits without limit to tell the client. An application whose own
	// http.Server offers HTTP/2, the default with TLS, has to set
	// http.HTTP2Config.WriteByteTimeout there, to this same value, or
	// switch HTTP/2 off with http.Server.Protocols.
	//
	// Raise it for clients on links slower than that. Zero applies the
	// built-in default (30s); a negative value sets no deadline.
	ResponseWriteTimeout time.Duration

	// ReadHeaderTimeout bounds how long server.NewServer's http.Server
	// waits to finish reading a request's headers, mitigating a
	// slow-header ("slowloris") connection. RequestTimeout's
	// context.WithTimeout does not help here: that context is only
	// created after the full body has already been read (handler.go), so
	// it cannot bound header- or body-read time. This field only applies
	// to the server.NewServer convenience wrapper; a caller that mounts
	// Handler into their own http.Server must set connection-level
	// timeouts themselves. With Server.TLSConfig it also bounds the TLS
	// handshake. Zero applies the built-in default (10s, or ReadTimeout if
	// that is shorter); it cannot be switched off, and may not exceed
	// ReadTimeout, which covers the headers too.
	ReadHeaderTimeout time.Duration
	// ReadTimeout is the http.Server.ReadTimeout of server.NewServer,
	// covering a request's headers and body. For the body, the Handler
	// replaces it with BodyReadTimeout, which is therefore the field to
	// raise for large or slow requests; this one remains in effect until
	// the Handler runs. Only applies to server.NewServer. Zero applies the
	// built-in default (30s); it cannot be switched off.
	ReadTimeout time.Duration
	// IdleTimeout bounds how long server.NewServer's http.Server keeps an
	// idle keep-alive connection open between requests. Only applies to
	// server.NewServer. Zero applies the built-in default (120s, so that
	// clients polling every minute keep theirs); it cannot be switched off.
	//
	// http.Server.WriteTimeout is deliberately not set: it counts from the
	// end of the request's headers, so it would include a
	// SubscriptionPolledRefresh's wait and cut long polls short.
	// ResponseWriteTimeout covers the writing alone.
	IdleTimeout time.Duration
}

// backendTimeoutGrace is how far BackendTimeout's default sits beyond
// RequestTimeout: the request's own context deadline should be what a
// cooperative backend observes, and this hard ceiling only catches the
// ones that do not.
const backendTimeoutGrace = 5 * time.Second

// validate reports the settings that have no meaning or contradict each
// other, all of them at once. c must not have been through WithDefaults,
// which would hide some.
func (c Config) validate() error {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf("server: "+format, args...))
	}
	for _, f := range []struct {
		name     string
		negative bool
	}{
		{"MaxRequestBodyBytes", c.MaxRequestBodyBytes < 0},
		{"RequestTimeout", c.RequestTimeout < 0},
		{"MaxPolledRefreshWait", c.MaxPolledRefreshWait < 0},
		{"MaxConcurrentPolls", c.MaxConcurrentPolls < 0},
		{"ReapInterval", c.ReapInterval < 0},
		{"DefaultSubscriptionPingRate", c.DefaultSubscriptionPingRate < 0},
		{"DefaultSamplingRate", c.DefaultSamplingRate < 0},
		{"MaxBufferedSamplesPerItem", c.MaxBufferedSamplesPerItem < 0},
		{"PollTimeout", c.PollTimeout < 0},
		{"ReadHeaderTimeout", c.ReadHeaderTimeout < 0},
		{"ReadTimeout", c.ReadTimeout < 0},
		{"IdleTimeout", c.IdleTimeout < 0},
	} {
		if f.negative {
			add("Config.%s is negative, but cannot be switched off; leave it at zero for the default", f.name)
		}
	}
	if m := c.ReapGraceMultiplier; m != 0 && !(m >= 1 && m <= math.MaxFloat64) {
		add("Config.ReapGraceMultiplier is %v, but has to be a number of at least 1", m)
	}

	d := c.WithDefaults()
	if polls, requests := d.MaxConcurrentPolledRefresh, d.MaxConcurrentRequests; polls > 0 && c.MaxConcurrentPolledRefresh == 0 && requests == 1 {
		add("Config.MaxConcurrentRequests is 1, which leaves no slot for other operations while a long poll waits; " +
			"raise it, or set Config.MaxConcurrentPolledRefresh to a negative value if long polls may take the only one")
	} else if polls > 0 && requests > 0 && polls >= requests {
		add("Config.MaxConcurrentPolledRefresh (%d) leaves other operations nothing of Config.MaxConcurrentRequests (%d); "+
			"raise the latter, or set the former to a negative value if long polls may take every slot", polls, requests)
	}
	if c.MaxTotalSubscribedItems > 0 && c.MaxItemsPerSubscription > c.MaxTotalSubscribedItems {
		add("Config.MaxItemsPerSubscription (%d) is more than all subscriptions together may hold, Config.MaxTotalSubscribedItems (%d)",
			c.MaxItemsPerSubscription, c.MaxTotalSubscribedItems)
	}
	if d.MinSamplingRate > d.DefaultSamplingRate {
		add("Config.MinSamplingRate (%v) is longer than Config.DefaultSamplingRate (%v), which no item would get",
			d.MinSamplingRate, d.DefaultSamplingRate)
	}
	if longest := d.MaxSubscriptionPingRate; longest > 0 && d.DefaultSubscriptionPingRate > longest {
		add("Config.DefaultSubscriptionPingRate (%v) is longer than Config.MaxSubscriptionPingRate (%v)",
			d.DefaultSubscriptionPingRate, longest)
	}
	if d.ReadTimeout > 0 && d.ReadHeaderTimeout > d.ReadTimeout {
		add("Config.ReadHeaderTimeout (%v) is longer than Config.ReadTimeout (%v), which includes it", d.ReadHeaderTimeout, d.ReadTimeout)
	}
	if d.MaxResponseBytes < 0 && d.MaxBufferedBytes > 0 {
		add("Config.MaxResponseBytes is negative, for no limit, but a response cannot be larger than Config.MaxBufferedBytes (%d); "+
			"set that to a negative value as well, or choose a limit for responses", d.MaxBufferedBytes)
	} else if budget, need := d.MaxBufferedBytes, d.largestRequest(); budget > 0 && budget < need {
		add("Config.MaxBufferedBytes (%d) is less than the %d a single request takes at Config.MaxRequestBodyBytes (%d) and Config.MaxResponseBytes (%d)",
			budget, need, d.MaxRequestBodyBytes, d.MaxResponseBytes)
	}
	return errors.Join(problems...)
}

// WithDefaults returns a copy of c with every unset (zero-value) field
// replaced by its built-in default. server.New/server.NewServer call
// this internally, but it is also exported so an embedding application
// can inspect the effective, fully-resolved limits — e.g. for logging or
// a health/diagnostics endpoint — without constructing a real
// backend.Backend just to get a *Handler.
func (c Config) WithDefaults() Config {
	// Exactly zero (unset) gets the default; a negative value is a
	// deliberate "no limit" request and must survive WithDefaults
	// unchanged — checkItemCount/checkSubscriptionItemCount and
	// subscription.Create already treat <= 0 as unlimited downstream, but
	// only if WithDefaults doesn't clobber it first.
	if c.MaxItemsPerRequest == 0 {
		c.MaxItemsPerRequest = 1000
	}
	if c.MaxItemsPerSubscription == 0 {
		c.MaxItemsPerSubscription = 1000
		if total := c.MaxTotalSubscribedItems; total > 0 {
			c.MaxItemsPerSubscription = min(1000, total)
		}
	}
	if c.MaxConcurrentSubscriptions == 0 {
		c.MaxConcurrentSubscriptions = 10000
	}
	if c.MaxBrowseElements == 0 {
		c.MaxBrowseElements = 5000
	}
	if c.MaxTotalSubscribedItems == 0 {
		c.MaxTotalSubscribedItems = 200000
	}
	if c.MaxTotalBufferedSamples == 0 {
		c.MaxTotalBufferedSamples = 1000000
	}
	if c.MaxConcurrentRequests == 0 {
		c.MaxConcurrentRequests = 1024
	}
	if c.MaxConcurrentBackendCalls == 0 {
		c.MaxConcurrentBackendCalls = -1 // no bound
	}
	if c.ContinuationPointTTL == 0 {
		c.ContinuationPointTTL = 10 * time.Minute
	}
	if c.StatusCacheTTL == 0 {
		c.StatusCacheTTL = 250 * time.Millisecond
	}
	if c.MaxRequestBodyBytes == 0 {
		c.MaxRequestBodyBytes = 4 << 20 // 4 MiB
	}
	if c.MaxIdentifierLength == 0 {
		c.MaxIdentifierLength = 1024
	}
	if c.MaxResponseBytes == 0 {
		c.MaxResponseBytes = 32 << 20 // 32 MiB
	}
	if c.MaxBufferedBytes == 0 {
		c.MaxBufferedBytes = max(256<<20, c.largestRequest())
	}
	if c.MaxElementDepth == 0 {
		c.MaxElementDepth = wire.DefaultMaxElementDepth
	}
	if c.RequestTimeout == 0 {
		c.RequestTimeout = 30 * time.Second
	}
	if c.MaxConcurrentPolledRefresh == 0 && c.MaxConcurrentRequests > 0 {
		// Three quarters, so a saturated long-poll population still leaves
		// a quarter of the capacity for the operations that answer in
		// milliseconds. At least one, so a tiny MaxConcurrentRequests does
		// not disable polling outright.
		c.MaxConcurrentPolledRefresh = max(1, c.MaxConcurrentRequests*3/4)
	}
	if c.BackendTimeout == 0 {
		c.BackendTimeout = c.RequestTimeout + backendTimeoutGrace
	}
	if c.MaxPolledRefreshWait == 0 {
		// 120s, not 90s: two minutes are a likely choice of a client, and a
		// ceiling below what clients choose turns every poll into a clamp
		// (or, with StrictHoldTime, a fault). The specification names no
		// number for HoldTime.
		c.MaxPolledRefreshWait = 120 * time.Second
	}
	if c.BodyReadTimeout == 0 {
		c.BodyReadTimeout = 30 * time.Second
	}
	if c.ResponseWriteTimeout == 0 {
		c.ResponseWriteTimeout = 30 * time.Second
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = 30 * time.Second
	}
	if c.ReadHeaderTimeout == 0 {
		c.ReadHeaderTimeout = 10 * time.Second
		if c.ReadTimeout > 0 {
			c.ReadHeaderTimeout = min(c.ReadHeaderTimeout, c.ReadTimeout)
		}
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = 120 * time.Second
	}
	// The seven fields this struct only forwards to subscription.Config
	// are resolved here too, from that package's own defaults. WithDefaults
	// promises "every unset field replaced by its built-in default" and is
	// exported precisely so an application can inspect the effective
	// limits — for a log line, a diagnostics endpoint, a sizing
	// calculation. Leaving these seven at zero made that inspection wrong
	// in exactly the places where the numbers matter.
	c.applySubscriptionDefaults()
	return c
}

// largestRequest is how much of MaxBufferedBytes a request takes whose body
// and response are as large as they may be. The body is taken to be one
// long value. c must have those two defaults applied.
func (c Config) largestRequest() int64 {
	const huge = 1 << 60 // someone's idea of no limit; must not overflow
	return min(c.MaxRequestBodyBytes, huge)*(1+decodedTextFactor) + min(max(0, c.MaxResponseBytes), huge)
}

// applySubscriptionDefaults fills in the fields whose real defaults live
// in subscription.Config, by asking that package rather than restating
// its numbers here — two copies of a default is how they drift.
func (c *Config) applySubscriptionDefaults() {
	d := subscription.Config{
		MaxConcurrentPolls:          c.MaxConcurrentPolls,
		ReapInterval:                c.ReapInterval,
		ReapGraceMultiplier:         c.ReapGraceMultiplier,
		DefaultSubscriptionPingRate: c.DefaultSubscriptionPingRate,
		DefaultSamplingRate:         c.DefaultSamplingRate,
		MaxBufferedSamplesPerItem:   c.MaxBufferedSamplesPerItem,
		PollTimeout:                 c.PollTimeout,
	}.WithDefaults()
	c.MaxConcurrentPolls = d.MaxConcurrentPolls
	c.ReapInterval = d.ReapInterval
	c.ReapGraceMultiplier = d.ReapGraceMultiplier
	c.DefaultSubscriptionPingRate = d.DefaultSubscriptionPingRate
	c.DefaultSamplingRate = d.DefaultSamplingRate
	if c.MinSamplingRate == 0 {
		c.MinSamplingRate = min(100*time.Millisecond, c.DefaultSamplingRate)
	}
	if c.MaxSubscriptionPingRate == 0 {
		c.MaxSubscriptionPingRate = max(24*time.Hour, c.DefaultSubscriptionPingRate)
	}
	c.MaxBufferedSamplesPerItem = d.MaxBufferedSamplesPerItem
	c.PollTimeout = d.PollTimeout
}

// subscriptionConfig maps Config's overlapping fields onto
// subscription.Config; fields not set (zero) are left for
// subscription.Config's own defaults to fill in.
func (c Config) subscriptionConfig() subscription.Config {
	return subscription.Config{
		MaxConcurrentSubscriptions:  c.MaxConcurrentSubscriptions,
		MaxConcurrentPolls:          c.MaxConcurrentPolls,
		ReapInterval:                c.ReapInterval,
		ReapGraceMultiplier:         c.ReapGraceMultiplier,
		DefaultSubscriptionPingRate: c.DefaultSubscriptionPingRate,
		DefaultSamplingRate:         c.DefaultSamplingRate,
		MinSamplingRate:             c.MinSamplingRate,
		MaxSubscriptionPingRate:     c.MaxSubscriptionPingRate,
		MaxBufferedSamplesPerItem:   c.MaxBufferedSamplesPerItem,
		PollTimeout:                 c.PollTimeout,
		BackendTimeout:              c.BackendTimeout,
		MaxTotalSubscribedItems:     c.MaxTotalSubscribedItems,
		MaxTotalBufferedSamples:     c.MaxTotalBufferedSamples,
	}
}
