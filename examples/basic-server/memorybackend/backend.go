// Package memorybackend is a small in-memory backend.Backend
// implementation used by examples/basic-server to demonstrate this
// library end to end. It is example code, not part of the library's
// public API, and intentionally has no production-specific concerns
// (persistence, authentication, real device I/O) — see
// docs/backend-implementation.md for what a real backend needs to
// consider instead.
package memorybackend

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

type item struct {
	mu       sync.Mutex
	value    xmlda.Value
	quality  xmlda.OPCQuality
	ts       time.Time
	writable bool
	// typ is the item's type if it is a scalar, "" for an array. A Write
	// does not change it. None of the arrays here can be written.
	typ         xmlda.ScalarType
	description string
	// hasRange/rangeMin/rangeMax demonstrate backend.WriteOutcome.Clamped
	// (REQ-WRITE-005): a Write of an int32 value outside [rangeMin,
	// rangeMax] is clamped rather than rejected. Only meaningful when
	// hasRange is true and the item's value is a TypeInt32 scalar.
	hasRange           bool
	rangeMin, rangeMax int32
	// simulated items are those simulate changes.
	simulated bool
}

// VendorNamespace qualifies the names of this backend's own item properties.
const VendorNamespace = "http://example.com/gopcxmlda-server/memorybackend"

type watcher struct {
	ch   chan backend.ChangeEvent
	refs map[backend.ItemRef]bool
	// stop ends the watch, which closes ch.
	stop context.CancelFunc
}

// Backend is a small in-memory OPC XML-DA data source with a few static
// and periodically-changing demo items, and a two-level address space
// (a "Demo" branch containing the items) for Browse. It implements
// backend.StatusProvider, backend.Reader (+ backend.ChangeNotifier),
// backend.Writer, backend.Browser, and backend.PropertyReader.
type Backend struct {
	mu       sync.RWMutex
	items    map[backend.ItemRef]*item
	tree     map[string][]string // parent item name ("" = root) -> child names
	watchers []*watcher
	start    time.Time

	// ctx/cancel are this Backend's own lifecycle, independent of any
	// caller-supplied context — see WatchItems's cleanup goroutine and
	// Close's doc comment for why this matters.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New constructs a Backend and starts its background value simulator.
// Call Close to stop it — see Close's doc comment for the shutdown
// contract this mirrors from subscription.Manager.
func New() *Backend {
	ctx, cancel := context.WithCancel(context.Background())
	b := &Backend{
		items: map[backend.ItemRef]*item{},
		tree: map[string][]string{
			"":     {"Demo"},
			"Demo": {"Counter", "Temperature", "Switch", "Message", "Readings"},
		},
		start:  time.Now(),
		ctx:    ctx,
		cancel: cancel,
	}
	b.addItem("Demo/Counter", xmlda.NewInt32(0), true,
		"An incrementing counter; also directly writable. Writes are clamped to [0, 1000] (demonstrates WriteOutcome.Clamped / S_CLAMP).")
	b.addItem("Demo/Temperature", xmlda.NewFloat64(21.5), false, "A simulated read-only temperature reading.")
	b.addItem("Demo/Switch", xmlda.NewBool(false), true, "A writable boolean switch.")
	b.addItem("Demo/Message", xmlda.NewString("hello"), true, "A writable string value.")
	// An array-typed item. Arrays are ordinary process data in OPC (a
	// VT_ARRAY tag is the normal way a device exposes a block of
	// registers), and every example here was scalar-only for a while —
	// which is exactly why the missing xmlda.NewArrayValue went unnoticed
	// for so long. Keeping one in the example keeps that path exercised.
	b.addItem("Demo/Readings", xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{0, 0, 0, 0})), false,
		"A simulated read-only block of four sensor readings (ArrayOfDouble).")
	b.items[backend.ItemRef{ItemName: "Demo/Counter"}].hasRange = true
	b.items[backend.ItemRef{ItemName: "Demo/Counter"}].rangeMin = 0
	b.items[backend.ItemRef{ItemName: "Demo/Counter"}].rangeMax = 1000

	for _, name := range []string{"Demo/Counter", "Demo/Temperature", "Demo/Readings"} {
		b.items[backend.ItemRef{ItemName: name}].simulated = true
	}

	b.wg.Go(func() { b.simulate(ctx) })
	return b
}

// Close stops the background simulator and every WatchItems cleanup
// goroutine, and waits for all of them to exit — bounded by this
// Backend's own internal context, never by a caller-supplied one. A
// WatchItems cleanup goroutine also exits when its own caller cancels the
// context it passed in (the normal case, once the owning
// subscription.Manager tears the subscription down), but Close must not
// depend on that happening: an application calling Close directly (e.g.
// outside the ordering main.go happens to use, or before every
// subscription's context was cancelled) would otherwise hang here
// forever.
func (b *Backend) Close() {
	b.cancel()
	b.wg.Wait()
}

func (b *Backend) addItem(name string, v xmlda.Value, writable bool, description string) {
	b.items[backend.ItemRef{ItemName: name}] = &item{
		value: v, quality: xmlda.NewGoodQuality(), ts: time.Now(),
		writable: writable, typ: v.Type(), description: description,
	}
}

// simulate periodically updates Counter, Temperature and Readings to demonstrate
// Subscribe/SubscriptionPolledRefresh (and, via notify, push-mode
// delivery) with genuinely changing data. Its only abort path is ctx
// cancellation (from Close), checked on every tick.
func (b *Backend) simulate(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	counterRef := backend.ItemRef{ItemName: "Demo/Counter"}
	tempRef := backend.ItemRef{ItemName: "Demo/Temperature"}
	readingsRef := backend.ItemRef{ItemName: "Demo/Readings"}
	var steps int
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			steps++
			b.count(counterRef)

			temp := 21.5 + (rand.Float64()-0.5)*2
			b.setValue(tempRef, xmlda.NewFloat64(temp))

			readings := make([]float64, 4)
			for i := range readings {
				readings[i] = float64(steps) + float64(i)/10
			}
			b.setValue(readingsRef, xmlda.NewArrayValue(xmlda.NewFloat64Array(readings)))
		}
	}
}

func (b *Backend) setValue(ref backend.ItemRef, v xmlda.Value) {
	b.mu.RLock()
	itm, ok := b.items[ref]
	b.mu.RUnlock()
	if !ok {
		return
	}
	itm.mu.Lock()
	defer itm.mu.Unlock()
	b.store(ref, itm, v, xmlda.NewGoodQuality(), time.Now())
}

// count steps the counter on from what it holds, which a client may have
// written, within the item's range.
func (b *Backend) count(ref backend.ItemRef) {
	b.mu.RLock()
	itm, ok := b.items[ref]
	b.mu.RUnlock()
	if !ok {
		return
	}
	itm.mu.Lock()
	defer itm.mu.Unlock()
	n, err := itm.value.Int32()
	if err != nil || n >= itm.rangeMax {
		n = itm.rangeMin - 1
	}
	b.store(ref, itm, xmlda.NewInt32(n+1), xmlda.NewGoodQuality(), time.Now())
}

// store sets the item's state and tells the watchers. The caller holds itm.mu,
// which keeps the events of an item in the order of its changes.
func (b *Backend) store(ref backend.ItemRef, itm *item, v xmlda.Value, q xmlda.OPCQuality, ts time.Time) {
	itm.value, itm.quality, itm.ts = v, q, ts
	b.notify(ref, backend.ItemSample{Value: v, Quality: q, Timestamp: ts})
}

// notify pushes sample to every watcher currently interested in ref
// (push-mode subscription delivery). It never blocks. A watcher that has fallen
// so far behind that its buffer is full is given up: the server does not poll
// watched items, so a change that was merely dropped could be lost for good.
// Its channel is closed, and the server polls instead.
func (b *Backend) notify(ref backend.ItemRef, sample backend.ItemSample) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, w := range b.watchers {
		if !w.refs[ref] {
			continue
		}
		select {
		case w.ch <- backend.ChangeEvent{Ref: ref, Sample: sample}:
		default:
			w.stop()
		}
	}
}

// GetStatus implements backend.StatusProvider.
func (b *Backend) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	return backend.ServerStatus{
		State:              xmlda.ServerStateRunning,
		StartTime:          b.start,
		ProductVersion:     "0.1.0-example",
		VendorInfo:         "gopcxmlda-server basic-server example",
		SupportedLocaleIDs: []string{"en-US"},
	}, nil
}

// Read implements backend.Reader.
func (b *Backend) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	out := make([]backend.Result[backend.ItemSample], len(items))
	for i, it := range items {
		b.mu.RLock()
		itm, ok := b.items[it.Ref]
		b.mu.RUnlock()
		if !ok {
			out[i] = backend.Result[backend.ItemSample]{ResultID: xmlda.ErrUnknownItemName}
			continue
		}
		itm.mu.Lock()
		sample := backend.ItemSample{Value: itm.value, Quality: itm.quality, Timestamp: itm.ts}
		itm.mu.Unlock()
		out[i] = backend.Result[backend.ItemSample]{Value: sample}
	}
	return out, nil
}

// WatchItems implements backend.ChangeNotifier, making Backend's Reader
// support push-mode subscriptions (docs/architecture/subscription-model.md).
func (b *Backend) WatchItems(ctx context.Context, items []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	refs := make(map[backend.ItemRef]bool, len(items))
	for _, it := range items {
		refs[it.Ref] = true
	}
	ch := make(chan backend.ChangeEvent, 16+len(items))
	ctx, stop := context.WithCancel(ctx)
	w := &watcher{ch: ch, refs: refs, stop: stop}

	b.mu.Lock()
	b.watchers = append(b.watchers, w)
	b.mu.Unlock()

	b.wg.Go(func() {
		defer stop()
		select {
		case <-ctx.Done():
		case <-b.ctx.Done():
			// Close was called directly, independent of whether the
			// caller-supplied ctx (owned by whoever called WatchItems,
			// typically subscription.Manager) was ever cancelled — see
			// Close's doc comment.
		}
		b.mu.Lock()
		for i, ww := range b.watchers {
			if ww == w {
				b.watchers = append(b.watchers[:i], b.watchers[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
		close(ch)
	})
	return ch, nil
}

// Write implements backend.Writer.
func (b *Backend) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	out := make([]backend.Result[backend.WriteOutcome], len(items))
	for i, it := range items {
		b.mu.RLock()
		itm, ok := b.items[it.Ref]
		b.mu.RUnlock()
		if !ok {
			out[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrUnknownItemName}
			continue
		}
		if !itm.writable {
			out[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrReadOnly}
			continue
		}
		if it.Quality != nil && !it.Quality.IsGood() {
			// The value is a placeholder of the client's, which is not
			// looked at (§3.4.1, p.52).
			ts := time.Now()
			if it.Timestamp != nil {
				ts = *it.Timestamp
			}
			itm.mu.Lock()
			b.store(it.Ref, itm, itm.value, *it.Quality, ts)
			itm.mu.Unlock()
			continue
		}
		// An item has one type. What a client writes is converted to it, or
		// refused (§3.4.1, p.53). A nil value is refused, too: no item here
		// can be without one.
		v, err := it.Value.ConvertTo(itm.typ)
		switch {
		case errors.Is(err, xmlda.ErrValueOutOfRange):
			out[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrRange}
			continue
		case err != nil:
			out[i] = backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrBadType}
			continue
		}
		newValue := v
		clamped := false
		if itm.hasRange {
			if i32, err := newValue.Int32(); err == nil {
				switch {
				case i32 < itm.rangeMin:
					newValue, clamped = xmlda.NewInt32(itm.rangeMin), true
				case i32 > itm.rangeMax:
					newValue, clamped = xmlda.NewInt32(itm.rangeMax), true
				}
			}
		}

		quality, ts := xmlda.NewGoodQuality(), time.Now()
		if it.Quality != nil {
			quality = *it.Quality
		}
		if it.Timestamp != nil {
			ts = *it.Timestamp
		}
		itm.mu.Lock()
		b.store(it.Ref, itm, newValue, quality, ts)
		itm.mu.Unlock()
		if clamped {
			cv := newValue
			out[i] = backend.Result[backend.WriteOutcome]{Value: backend.WriteOutcome{Clamped: true, Value: &cv}}
		} else {
			out[i] = backend.Result[backend.WriteOutcome]{}
		}
	}
	return out, nil
}

// browseFilterMatches implements REQ-BROWSE-004's IsItem/HasChildren
// truth table for xmlda.BrowseFilter (§3.8.1, p.71): "item" keeps only
// actionable items, "branch" what is no mere item, an empty branch included,
// and "all" (or unset) everything.
func browseFilterMatches(filter xmlda.BrowseFilter, isItem, hasChildren bool) bool {
	switch filter {
	case xmlda.BrowseFilterItem:
		return isItem
	case xmlda.BrowseFilterBranch:
		return hasChildren || !isItem
	default: // "" or BrowseFilterAll
		return true
	}
}

// elementNamePattern compiles an ElementNameFilter, whose format is "identical
// to the format as defined in DA 2.0, and DA 3.0" (§3.8.1, p.70): "*" stands
// for any characters, "?" for one, "#" for one digit, "[abc]" and "[a-z]" for
// one of those in the list and "[!abc]" for one that is not in it. This
// backend ignores the case. An empty filter lets everything pass.
func elementNamePattern(filter string) (*regexp.Regexp, error) {
	if filter == "" {
		filter = "*"
	}
	var p strings.Builder
	p.WriteString("(?is)^")
	for rest := filter; rest != ""; {
		c, size := utf8.DecodeRuneInString(rest)
		rest = rest[size:]
		switch c {
		case '*':
			p.WriteString(".*")
		case '?':
			p.WriteString(".")
		case '#':
			p.WriteString("[0-9]")
		case '[':
			list, after, closed := strings.Cut(rest, "]")
			negated := strings.HasPrefix(list, "!")
			list = strings.TrimPrefix(list, "!")
			if !closed || list == "" {
				return nil, fmt.Errorf("memorybackend: incomplete list in %q", filter)
			}
			rest = after
			p.WriteString("[")
			if negated {
				p.WriteString("^")
			}
			// Only "-" keeps its meaning.
			p.WriteString(regexp.QuoteMeta(list))
			p.WriteString("]")
		default:
			p.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	p.WriteString("$")
	return regexp.Compile(p.String())
}

// propertiesFor returns itm's properties the way both GetProperties and
// Browse need them: every one if all is true, else those named in names. A
// name that itm does not have is E_INVALIDPID; it could be left out, too, see
// backend.PropertyRequest. Without includeValues the properties are the same,
// only without their values.
//
// One snapshot under one critical section — reading value/description via two
// separate lock/unlock pairs could otherwise mix two different generations of
// this item's state across a concurrent Write.
func propertiesFor(itm *item, all bool, names []xmlda.QName, includeValues bool) []backend.Property {
	itm.mu.Lock()
	props := []backend.Property{
		{ID: xmlda.PropDataType, Value: xmlda.NewQNameValue(itm.value.TypeName())},
		{ID: xmlda.PropDescription, Value: xmlda.NewString(itm.description)},
		{ID: xmlda.PropValue, Value: itm.value},
		// A property of this vendor's own: it needs the vendor's namespace.
		{Name: "simulated", Namespace: VendorNamespace, Description: "Whether the simulator changes the item", Value: xmlda.NewBool(itm.simulated)},
	}
	if itm.hasRange {
		props = append(props,
			backend.Property{ID: xmlda.PropHighEU, Value: xmlda.NewFloat64(float64(itm.rangeMax))},
			backend.Property{ID: xmlda.PropLowEU, Value: xmlda.NewFloat64(float64(itm.rangeMin))})
	}
	itm.mu.Unlock()

	if !includeValues {
		for i := range props {
			props[i].Value = xmlda.Value{}
		}
	}
	if all {
		return props
	}
	named := make([]backend.Property, 0, len(names))
	for _, name := range names {
		i := slices.IndexFunc(props, func(p backend.Property) bool { return p.QName() == name })
		if i < 0 {
			named = append(named, backend.Property{Name: name.Local, Namespace: name.Space, ResultID: xmlda.ErrInvalidPID})
			continue
		}
		named = append(named, props[i])
	}
	return named
}

// Browse implements backend.Browser — single-level (this demo address
// space is exactly two levels deep, so recursion is never needed).
// Honors Filter, ElementNameFilter (see elementNamePattern),
// ReturnAllProperties/PropertyNames/ReturnPropertyValues (via the same propertiesFor helper GetProperties
// uses), and MaxElementsReturned/ContinuationPoint pagination — the
// continuation point is this backend's own private cursor (a stringified
// offset into the filtered, sorted result set), opaque to the framework
// per docs/backend-implementation.md. VendorFilter is E_INVALIDFILTER: this
// demo backend has no filter of its own, and one that it cannot use must not
// be left out silently (backend.BrowseRequest).
func (b *Backend) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	parent := req.Ref.ItemName
	b.mu.RLock()
	level, isBranch := b.tree[parent]
	children := append([]string(nil), level...)
	_, isItem := b.items[req.Ref]
	b.mu.RUnlock()
	// No item here has a path. An item without children is a valid level, and
	// empty; what does not exist is an error, with the code that says so.
	switch {
	case req.Ref.ItemPath != "":
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemPath}
	case !isBranch && !isItem:
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrUnknownItemName}
	}
	if req.VendorFilter != "" {
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidFilter}
	}
	sort.Strings(children) // deterministic order, required for stable pagination across calls
	pattern, err := elementNamePattern(req.ElementNameFilter)
	if err != nil {
		return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidFilter, Err: err}
	}

	var candidates []backend.BrowseElement
	for _, name := range children {
		full := name
		if parent != "" {
			full = parent + "/" + name
		}
		ref := backend.ItemRef{ItemName: full}
		b.mu.RLock()
		itm, isItem := b.items[ref]
		_, hasChildren := b.tree[full]
		b.mu.RUnlock()

		if !browseFilterMatches(req.Filter, isItem, hasChildren) {
			continue
		}
		if !pattern.MatchString(name) {
			continue
		}

		el := backend.BrowseElement{Name: name, Ref: &ref, IsItem: isItem, HasChildren: hasChildren}
		if isItem && (req.ReturnAllProperties || len(req.PropertyNames) > 0) {
			el.Properties = propertiesFor(itm, req.ReturnAllProperties, req.PropertyNames, req.ReturnPropertyValues)
		}
		candidates = append(candidates, el)
	}

	start := 0
	if req.ContinuationPoint != "" {
		n, err := strconv.Atoi(req.ContinuationPoint)
		if err != nil || n < 0 || n > len(candidates) {
			return backend.BrowseResult{}, &backend.Error{Code: xmlda.ErrInvalidContinuationPoint,
				Err: fmt.Errorf("memorybackend: invalid continuation point %q", req.ContinuationPoint)}
		}
		start = n
	}

	end := len(candidates)
	moreElements := false
	if req.MaxElementsReturned > 0 && start+req.MaxElementsReturned < end {
		end = start + req.MaxElementsReturned
		moreElements = true
	}

	result := backend.BrowseResult{Elements: candidates[start:end], MoreElements: moreElements}
	if moreElements {
		result.ContinuationPoint = strconv.Itoa(end)
	}
	return result, nil
}

// GetProperties implements backend.PropertyReader.
func (b *Backend) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	out := make([]backend.Result[[]backend.Property], len(reqs))
	for i, r := range reqs {
		b.mu.RLock()
		itm, ok := b.items[r.Ref]
		b.mu.RUnlock()
		if !ok {
			out[i] = backend.Result[[]backend.Property]{ResultID: xmlda.ErrUnknownItemName}
			continue
		}
		out[i] = backend.Result[[]backend.Property]{Value: propertiesFor(itm, r.All, r.Names, r.IncludeValues)}
	}
	return out, nil
}
