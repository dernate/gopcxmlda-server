package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// localeSeer records the locale of every call it gets.
type localeSeer struct {
	backend.Backend
	mu   sync.Mutex
	seen []string
	// requested are the locales that the clients named.
	requested []string
}

func (b *localeSeer) note(ctx context.Context, op string) {
	id, ok := backend.LocaleFromContext(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, fmt.Sprintf("%s %q %v", op, id, ok))
	if req, ok := backend.RequestedLocaleFromContext(ctx); ok {
		b.requested = append(b.requested, req)
	} else {
		b.requested = append(b.requested, "none")
	}
}

// take returns the distinct calls since the last time, sorted.
func (b *localeSeer) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	seen := b.seen
	b.seen, b.requested = nil, nil
	slices.Sort(seen)
	return slices.Compact(seen)
}

func (b *localeSeer) GetStatus(ctx context.Context) (backend.ServerStatus, error) {
	b.note(ctx, "GetStatus")
	return b.Status.GetStatus(ctx)
}

func (b *localeSeer) Read(ctx context.Context, items []backend.ReadRequestItem) ([]backend.Result[backend.ItemSample], error) {
	b.note(ctx, "Read")
	return b.Reader.Read(ctx, items)
}

func (b *localeSeer) Write(ctx context.Context, items []backend.WriteRequestItem) ([]backend.Result[backend.WriteOutcome], error) {
	b.note(ctx, "Write")
	return b.Writer.Write(ctx, items)
}

func (b *localeSeer) Browse(ctx context.Context, req backend.BrowseRequest) (backend.BrowseResult, error) {
	b.note(ctx, "Browse")
	return b.Browser.Browse(ctx, req)
}

func (b *localeSeer) GetProperties(ctx context.Context, reqs []backend.PropertyRequest) ([]backend.Result[[]backend.Property], error) {
	b.note(ctx, "GetProperties")
	return b.Properties.GetProperties(ctx, reqs)
}

func (b *localeSeer) ReviseSamplingRates(ctx context.Context, reqs []backend.RateRequest) ([]time.Duration, error) {
	b.note(ctx, "ReviseSamplingRates")
	return make([]time.Duration, len(reqs)), nil
}

// watchingSeer is a localeSeer that is asked to push. It declines.
type watchingSeer struct{ *localeSeer }

func (b watchingSeer) WatchItems(ctx context.Context, _ []backend.WatchRequest) (<-chan backend.ChangeEvent, error) {
	b.note(ctx, "WatchItems")
	return nil, errors.New("not now")
}

// TestLocale_ReachesTheBackend: "Some data in the response of a server is
// subject to localization", values of type string among it (§2.4, p.10), and
// the backend is the only one that can do it. It gets the locale the client is
// told was used, and can tell the invariant one, whose ID is the empty string,
// from none.
func TestLocale_ReachesTheBackend(t *testing.T) {
	for name, tc := range map[string]struct {
		supported []string
		attr      string
		want      string // ID and ok
	}{
		"requested":                     {[]string{"en-US", "de-DE", ""}, `LocaleID="de-DE"`, `"de-DE" true`},
		"best match":                    {[]string{"en-US", "de-DE", ""}, `LocaleID="de-AT"`, `"de-DE" true`},
		"neutral preferred":             {[]string{"en-US", "de-DE", "de"}, `LocaleID="de-AT"`, `"de" true`},
		"not requested":                 {[]string{"en-US", "de-DE", ""}, ``, `"en-US" true`},
		"invariant":                     {[]string{"en-US", "de-DE", ""}, `LocaleID=""`, `"" true`},
		"invariant, but not supported":  {[]string{"en-US", "de-DE"}, `LocaleID=""`, `"en-US" true`},
		"the backend names no locales":  {nil, `LocaleID="de-DE"`, `"" false`},
		"no locales, invariant request": {nil, `LocaleID=""`, `"" false`},
	} {
		for _, watch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/watch=%v", name, watch), func(t *testing.T) {
				st, r, clk := newTestStatus(), newTestReader(), clocktest.New(testEpoch)
				st.SetLocales(tc.supported)
				ref := backend.ItemRef{ItemName: "A"}
				r.Set(ref, xmlda.NewInt32(1))
				seer := &localeSeer{Backend: backend.Backend{Status: st, Reader: r, Writer: echoWriter{}, Browser: &testBrowser{},
					Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{ref: nil}}}}
				be := backend.Backend{Status: seer, Reader: seer, Writer: seer, Browser: seer, Properties: seer}
				if watch {
					be.Reader = watchingSeer{seer}
				}
				h := newTestHandler(t, be, Config{ReapInterval: time.Hour, StatusCacheTTL: time.Hour}, clk)
				postSOAP(t, h, opElement("Read", "", "")) // fetches the status
				if got := seer.take(); !slices.Equal(got, []string{`GetStatus "" false`}) {
					t.Errorf("the server's own question for the status: %v", got)
				}

				options, list := `<Options `+tc.attr+`/>`, `<ItemList><Items ItemName="A"/></ItemList>`
				check := func(op, body string, calls ...string) {
					t.Helper()
					raw := readBody(t, postSOAP(t, h, body))
					if strings.Contains(raw, "Fault>") {
						t.Fatalf("%s: %s", op, raw)
					}
					for i := range calls {
						calls[i] += " " + tc.want
					}
					if got := seer.take(); !slices.Equal(got, calls) {
						t.Errorf("%s: the backend saw %v, want %v", op, got, calls)
					}
				}
				check("Read", opElement("Read", "", options+list), "Read")
				check("Write", opElement("Write", `ReturnValuesOnReply="true"`, options+`<ItemList>`+writeItem("A", intValue)+`</ItemList>`), "Read", "Write")
				check("Browse", opElement("Browse", tc.attr, ""), "Browse")
				check("GetProperties", opElement("GetProperties", tc.attr+` ReturnAllProperties="true"`, `<ItemIDs ItemName="A"/>`), "GetProperties")
				subscribed := []string{"Read", "ReviseSamplingRates"}
				if watch {
					subscribed = append(subscribed, "WatchItems")
				}
				check("Subscribe", opElement("Subscribe", `ReturnValuesOnReply="true"`, options+list), subscribed...)
				clk.Advance(3 * time.Second)
				if got, want := seer.take(), []string{"Read " + tc.want}; !slices.Equal(got, want) {
					t.Errorf("polls of the subscription: %v, want %v", got, want)
				}
			})
		}
	}
}

// TestHandleGetStatus_InvariantLocale: StatusInfo in the invariant locale has
// to be asked for like that in any other. Its ID, "", used to stand for no
// locale as well, so the client got the default one's text and no
// RevisedLocaleID to tell it so.
func TestHandleGetStatus_InvariantLocale(t *testing.T) {
	for _, tc := range []struct {
		supported []string
		attr      string
		info      string
		calls     []string
	}{
		{[]string{"de-DE", ""}, `LocaleID=""`, "invariant", []string{"none", ""}},
		{[]string{"de-DE", ""}, ``, "default", []string{"none"}},
		{[]string{"de-DE"}, `LocaleID=""`, "default", []string{"none"}},
		{[]string{"", "de-DE"}, `LocaleID="fr"`, "invariant", []string{"none", ""}},
		{nil, `LocaleID="fr"`, "default", []string{"none"}},
	} {
		be, st, _ := newMinimalBackend()
		st.SetLocales(tc.supported)
		st.SetStatusInfo("", "invariant")
		st.SetStatusInfo("none", "default")
		h := newTestHandler(t, be, Config{}, nil)
		got := decodeResponse[wire.GetStatusResponse](t, postSOAP(t, h, opElement("GetStatus", tc.attr, "")))
		if calls := st.CalledLocales(); got.Status.StatusInfo != tc.info || !slices.Equal(calls, tc.calls) {
			t.Errorf("%q with %q supported: StatusInfo %q from calls %q, want %q from %q", tc.attr, tc.supported, got.Status.StatusInfo, calls, tc.info, tc.calls)
		}
	}
}

// TestErrorText_UnknownLocaleIsUndetermined: the hook, too, can tell a server
// without locales from the invariant one.
func TestErrorText_UnknownLocaleIsUndetermined(t *testing.T) {
	for want, supported := range map[string][]string{"[und] ": nil, "[] ": {""}} {
		be, st, _ := newMinimalBackend()
		st.SetLocales(supported)
		h := newTestHandler(t, be, Config{ErrorText: hookText}, nil)
		for name, body := range map[string]string{
			"result": `<Options LocaleID=""/><ItemList><Items ItemName="unknown"/></ItemList>`,
			"fault":  `<Options LocaleID=""/>`,
		} {
			if raw := readBody(t, postSOAP(t, h, opElement("Read", "", body))); !strings.Contains(raw, want+"E_") {
				t.Errorf("%s: want a text with %q in %s", name, want, raw)
			}
		}
	}
}

// TestLocale_RequestedReachesTheBackend: "A server that supports locale
// specific conversions should check the LocaleID specified in the request", and
// answers E_BADTYPE "if it does not support the locale specified" (§3.4.1,
// p.53). The locale the reply is in, which a server chooses, hides that.
func TestLocale_RequestedReachesTheBackend(t *testing.T) {
	for attr, want := range map[string]string{
		`LocaleID="fr"`:    "fr",
		`LocaleID="de-AT"`: "de-AT",
		`LocaleID="de-de"`: "de-de",
		`LocaleID=""`:      "",
		``:                 "none",
	} {
		for _, supported := range [][]string{{"en-US", "de-DE"}, nil} {
			st, r, clk := newTestStatus(), newTestReader(), clocktest.New(testEpoch)
			st.SetLocales(supported)
			ref := backend.ItemRef{ItemName: "A"}
			r.Set(ref, xmlda.NewInt32(1))
			seer := &localeSeer{Backend: backend.Backend{Status: st, Reader: r, Writer: echoWriter{}, Browser: &testBrowser{},
				Properties: &testProperties{props: map[backend.ItemRef][]backend.Property{ref: nil}}}}
			be := backend.Backend{Status: seer, Reader: watchingSeer{seer}, Writer: seer, Browser: seer, Properties: seer}
			h := newTestHandler(t, be, Config{ReapInterval: time.Hour, StatusCacheTTL: time.Hour}, clk)
			postSOAP(t, h, opElement("Read", "", "")) // fetches the status
			seer.take()
			check := func(op string, atLeast int) {
				t.Helper()
				seer.mu.Lock()
				got := slices.Clone(seer.requested)
				seer.mu.Unlock()
				seer.take()
				if len(got) < atLeast || slices.ContainsFunc(got, func(id string) bool { return id != want }) {
					t.Errorf("%s with %q and %q supported: the backend saw %q, want %q", op, attr, supported, got, want)
				}
			}
			options, list := `<Options `+attr+`/>`, `<ItemList><Items ItemName="A"/></ItemList>`
			for op, body := range map[string]string{
				"Read":          opElement("Read", "", options+list),
				"Write":         opElement("Write", `ReturnValuesOnReply="true"`, options+`<ItemList>`+writeItem("A", intValue)+`</ItemList>`),
				"Browse":        opElement("Browse", attr, ""),
				"GetProperties": opElement("GetProperties", attr+` ReturnAllProperties="true"`, `<ItemIDs ItemName="A"/>`),
			} {
				postSOAP(t, h, body)
				check(op, 1)
			}
			postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="true"`, options+list))
			check("Subscribe", 3)
			clk.Advance(3 * time.Second)
			check("a poll", 1)
			if want == "fr" && supported != nil {
				seer.take()
				h.cfg.StatusCacheTTL = 0
				postSOAP(t, h, opElement("GetStatus", attr, ""))
				seer.mu.Lock()
				got := slices.Clone(seer.requested)
				seer.mu.Unlock()
				if !slices.Equal(got, []string{"none", "fr"}) {
					t.Errorf("GetStatus: the backend saw %q, want the server's own question and the client's", got)
				}
			}
		}
	}
}
