package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// outline returns the first letter of each value in a refresh reply, after a
// "!" if the entry is marked, and "#" for an entry with E_OUTOFMEMORY and
// without a value. A reply with a "!" and no DataBufferOverflow, or the other
// way round, is an error, except that a "#" has no place for a mark.
func outline(t *testing.T, raw string) string {
	t.Helper()
	if strings.Contains(raw, "Fault>") {
		return "fault"
	}
	res := decodeResponseFrom[wire.SubscriptionPolledRefreshResponse](t, raw)
	var out strings.Builder
	for _, l := range res.RItemList {
		for _, iv := range l.Items {
			if iv.ResultID == xmlda.ErrOutOfMemory {
				if iv.Value != nil {
					t.Errorf("E_OUTOFMEMORY with a value")
				}
				out.WriteString("#")
				continue
			}
			if iv.ResultID == xmlda.SuccessDataQueueOverflow {
				out.WriteString("!")
			}
			s, err := iv.Value.StringValue()
			if err != nil || s == "" {
				t.Fatalf("value %v: %v", iv.Value, err)
			}
			out.WriteString(s[:1])
		}
	}
	if s := out.String(); res.DataBufferOverflow != strings.Contains(s, "!") && !strings.Contains(s, "#") {
		t.Errorf("%q with DataBufferOverflow = %v", s, res.DataBufferOverflow)
	}
	return out.String()
}

// TestPolledRefresh_OversizeValue: a value that no reply has room for is an item
// error (§2.6), told once; the other item gets its values at every refresh.
func TestPolledRefresh_OversizeValue(t *testing.T) {
	huge := "h" + strings.Repeat("v", 9000)
	type step struct {
		a, b, all, want string // a and b are set before, "" for no change
		lost            bool   // the client does not get the reply
	}
	for name, tc := range map[string]struct {
		first     string // of A
		buffering string // "" for both
		steps     []step
	}{
		"a change is told once": {"a", "", []step{
			{huge, "1", "false", "#1", false},
			{"", "", "false", "", false},
			{"", "2", "false", "2", false},
			{"b", "", "false", "b", false},
		}},
		"a first value is told once": {huge, "", []step{
			{"", "", "false", "#0", false},
			{"", "1", "false", "1", false},
			{"b", "", "false", "b", false},
		}},
		"ReturnAllItems says it each time, and has all others": {"a", "", []step{
			{huge, "1", "true", "#1", false},
			{"", "", "true", "#1", false},
			{"", "", "false", "", false},
			{"b", "", "true", "b1", false},
		}},
		"a lost reply told nobody": {"a", "", []step{
			{huge, "1", "false", "#1", true},
			{"", "", "false", "#1", true},
			{"", "", "false", "#1", false},
			{"", "", "false", "", false},
		}},
		"one oversize value after another": {"a", "", []step{
			{huge, "", "false", "#", false},
			{"g" + huge, "", "false", "#", false},
			{"", "1", "false", "1", false},
		}},
		"a newer value takes its place": {"a", "true", []step{
			{huge, "1", "false", "#1", true},
			{"b", "", "false", "!b1", false},
			{"", "", "false", "", false},
		}},
	} {
		for _, buffering := range []string{"false", "true"} {
			if tc.buffering != "" && tc.buffering != buffering {
				continue
			}
			t.Run(name+"/EnableBuffering="+buffering, func(t *testing.T) {
				clk, r := clocktest.New(testEpoch), newTestReader()
				set := func(name, value string) {
					if value != "" {
						r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(value))
					}
				}
				set("A", tc.first)
				set("B", "0")
				h := newTestHandler(t, backend.Backend{Status: newTestStatus(), Reader: r},
					Config{ReapInterval: time.Hour, DefaultSamplingRate: time.Second, MaxResponseBytes: 5000}, clk)
				returned := fmt.Sprint(tc.first != huge)
				handle := decodeResponse[wire.SubscribeResponse](t, postSOAP(t, h, opElement("Subscribe", `ReturnValuesOnReply="`+returned+`"`,
					`<ItemList EnableBuffering="`+buffering+`"><Items ItemName="A"/><Items ItemName="B"/></ItemList>`))).ServerSubHandle
				for i, s := range tc.steps {
					set("A", s.a)
					set("B", s.b)
					clk.Advance(time.Second)
					if s.lost {
						postLossy(h, refreshBody(s.all, handle), "while writing", nil)
						continue
					}
					raw := readBody(t, postSOAP(t, h, strings.Replace(refreshBody(s.all, handle),
						"<ServerSubHandles>", `<Options ReturnDiagnosticInfo="true"/><ServerSubHandles>`, 1)))
					if got := outline(t, raw); got != s.want {
						t.Errorf("refresh %d: %q, want %q", i, got, s.want)
					}
					if strings.Contains(s.want, "#") && !strings.Contains(raw, "too large for a reply") {
						t.Errorf("refresh %d does not say why: %.500s", i, raw)
					}
				}
			})
		}
	}
}

// TestPolledRefresh_ReturnAllItemsWithoutRoomForAll: a value that fits into a reply
// of its own is not given up because of the others that were asked for.
func TestPolledRefresh_ReturnAllItemsWithoutRoomForAll(t *testing.T) {
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 8000}, "A", "B", "C")
	for _, name := range []string{"A", "B", "C"} {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(strings.ToLower(name)+strings.Repeat("v", 3000)))
	}
	fake.Advance(time.Second)
	for i, s := range []struct{ all, want string }{{"true", "ab#"}, {"false", "c"}, {"false", ""}, {"true", "ab#"}, {"true", "#bc"}} {
		if got := outline(t, readBody(t, postSOAP(t, h, refreshBody(s.all, handles...)))); len(got) != len(s.want) ||
			i < 3 && got != s.want || i == 4 && !strings.Contains(got, "c") {
			t.Errorf("refresh %d: %q, want %q", i, got, s.want)
		}
	}
}

// TestPolledRefresh_OversizeValueWithALongText: the Errors element that comes with
// E_OUTOFMEMORY takes room as well, and what it takes it from follows. The
// operator learns which item it is.
func TestPolledRefresh_OversizeValueWithALongText(t *testing.T) {
	log := &recordingLogger{}
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 8000,
		ErrorText: func(c xmlda.ErrorCode, _ string) string {
			if c == xmlda.ErrOutOfMemory {
				return strings.Repeat("t", 2000)
			}
			return c.Local
		}}, "A", "B", "C")
	h.log = log
	for name, size := range map[string]int{"A": 9000, "B": 3000, "C": 3000} {
		r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(strings.ToLower(name)+strings.Repeat("v", size)))
	}
	fake.Advance(time.Second)
	for i, want := range []string{"#b", "c", ""} {
		if got := outline(t, readBody(t, postSOAP(t, h, refreshBody("false", handles...)))); got != want {
			t.Errorf("refresh %d: %q, want %q", i, got, want)
		}
	}
	if s := strings.Join(log.Lines(), "\n"); strings.Count(s, "a value is too large for any reply") != 1 || !strings.Contains(s, "itemName A limit Config.MaxResponseBytes value 8000") {
		t.Errorf("log: %s", s)
	}
}

// TestPolledRefresh_OversizeDoesNotDependOnTheRequest: whether a value is given up
// does not depend on how many other subscriptions the client asks for, except for
// the few bytes that a reduced reply keeps free for the text of a result code.
func TestPolledRefresh_OversizeDoesNotDependOnTheRequest(t *testing.T) {
	names := []string{"A", "B", "C", "D", "E"}
	told, differ := map[bool]int{}, 0
	for size := 3000; size < 5000; size += 25 {
		var tooLarge [2]bool
		for k, n := range []int{1, len(names)} {
			h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 5000}, names[:n]...)
			for _, name := range names[:n] {
				r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString("b"))
			}
			r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewString(strings.Repeat("a", size)))
			fake.Advance(time.Second)
			got := ""
			for range 2 {
				got += outline(t, readBody(t, postSOAP(t, h, refreshBody("false", handles...))))
			}
			if len(got) != n {
				t.Errorf("%d bytes, %d subscriptions: %q", size, n, got)
			}
			tooLarge[k] = strings.Contains(got, "#")
		}
		if differ++; tooLarge[0] == tooLarge[1] {
			differ--
		} else if tooLarge[0] || differ > 200/25 {
			t.Errorf("%d bytes: too large alone %v, with others %v", size, tooLarge[0], tooLarge[1])
		}
		told[tooLarge[0]]++
	}
	if len(told) != 2 {
		t.Errorf("nothing was tested: %v", told)
	}
}

// TestPolledRefresh_OneItemIfTheEstimateIsWrong: Config.ErrorText has become
// talkative since the room was estimated, and the latest values of the items that
// were kept do not fit any more. One does, and the others follow.
func TestPolledRefresh_OneItemIfTheEstimateIsWrong(t *testing.T) {
	h, r, fake, handles := undeliveredSetup(t, Config{MaxResponseBytes: 8000}, "A", "B", "C")
	for _, c := range []string{"a", "b"} {
		for _, name := range []string{"A", "B", "C"} {
			r.Set(backend.ItemRef{ItemName: name}, xmlda.NewString(c+strings.Repeat("v", 3000)))
		}
		fake.Advance(time.Second)
	}
	calls := 0
	h.cfg.ErrorText = func(xmlda.ErrorCode, string) string {
		if calls++; calls <= 2 {
			return "short"
		}
		return strings.Repeat("t", 2000)
	}
	var got []string
	for range 5 {
		got = append(got, outline(t, readBody(t, postSOAP(t, h, refreshBody("false", handles...)))))
	}
	if s := strings.Join(got, " "); strings.Contains(s, "fault") || strings.Count(s, "b") != 3 {
		t.Errorf("got %q, want the last value of each item", got)
	}
}
