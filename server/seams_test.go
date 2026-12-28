package server

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestBackendTexts_AreReportedOnEveryPath: text that XML cannot contain is
// replaced on its way out, which is logged wherever it comes from.
func TestBackendTexts_AreReportedOnEveryPath(t *testing.T) {
	const bad = "bad\x01"
	quality, value, at := xmlda.NewGoodQuality(), xmlda.NewInt32(1), testEpoch
	written := func(o backend.Result[backend.WriteOutcome]) func(*backend.Backend, *Config) {
		return func(be *backend.Backend, _ *Config) { be.Writer = outcomeWriter{o} }
	}
	write := writeBody("true", diagOptions, writeItem("A", intValue))
	read := opElement("Read", "", `<ItemList><Items ItemName="none"/></ItemList>`)
	code := xmlda.ErrorCode{QName: xmlda.QName{Space: "urn:v", Local: "E_" + bad}}
	for name, tc := range map[string]struct {
		setup func(*backend.Backend, *Config)
		body  string
		log   string
	}{
		"DiagnosticInfo of a Write": {written(backend.Result[backend.WriteOutcome]{DiagnosticInfo: bad,
			Value: backend.WriteOutcome{Value: &value, Quality: &quality, Timestamp: &at}}), write, "field DiagnosticInfo"},
		"DiagnosticInfo of a failed Write": {written(backend.Result[backend.WriteOutcome]{ResultID: xmlda.ErrFail, DiagnosticInfo: bad}), write, "field DiagnosticInfo"},
		"ResultID of a Write":              {written(backend.Result[backend.WriteOutcome]{ResultID: code}), write, "field item ResultID"},
		"Config.ErrorText": {func(_ *backend.Backend, c *Config) {
			c.ErrorText = func(xmlda.ErrorCode, string) string { return bad }
		}, read, "field error text"},
		"Config.ErrorText for a fault": {func(_ *backend.Backend, c *Config) {
			c.ErrorText = func(xmlda.ErrorCode, string) string { return bad }
		}, opElement("Read", "", ""), "field error text"},
		"Config.RequiresFault": {func(_ *backend.Backend, c *Config) {
			c.RequiresFault = func(string, xmlda.ServerState) (bool, xmlda.ErrorCode) { return true, code }
		}, read, "field fault code"},
	} {
		t.Run(name, func(t *testing.T) {
			be, _, _ := newRWBackend(t)
			cfg := Config{}
			tc.setup(&be, &cfg)
			h := newTestHandler(t, be, cfg, clock.Real{})
			log := &recordingLogger{}
			h.log = log
			raw := readBody(t, postSOAP(t, h, tc.body))
			if !strings.Contains(raw, "bad\uFFFD") {
				t.Errorf("the text is not in the reply: %s", raw)
			}
			if logged := strings.Join(log.Lines(), "\n"); !strings.Contains(logged, "is not valid in XML") || !strings.Contains(logged, tc.log) {
				t.Errorf("not logged with %q: %s", tc.log, logged)
			}
		})
	}
}

// TestWrite_ReturnedValueIsTreatedAsRead: the reply of a Write carries "the
// same values that would have been returned" by a Read (§3.4.1, p.52), so a
// quality or timestamp that cannot be sent has the same consequence, except
// that the item has been written.
func TestWrite_ReturnedValueIsTreatedAsRead(t *testing.T) {
	undefined := xmlda.NewQuality("BAD", xmlda.LimitNone, 0)
	for name, tc := range map[string]struct {
		sample backend.ItemSample
		log    string
	}{
		"undefined quality":        {backend.ItemSample{Value: xmlda.NewInt32(1), Quality: undefined, Timestamp: testEpoch}, "quality for a written item cannot be encoded"},
		"value with a bad quality": {backend.ItemSample{Value: xmlda.NewInt32(1), Quality: xmlda.NewQuality(xmlda.QualityBad, xmlda.LimitNone, 0), Timestamp: testEpoch}, "a bad quality with which no value is sent"},
		"no timestamp":             {backend.ItemSample{Value: xmlda.NewInt32(1), Quality: xmlda.NewGoodQuality()}, "no usable timestamp"},
	} {
		t.Run(name, func(t *testing.T) {
			be, _, _ := newRWBackend(t)
			be.Reader, be.Writer = sampleReader{tc.sample}, outcomeWriter{}
			h := newTestHandler(t, be, Config{}, clock.Real{})
			log := &recordingLogger{}
			h.log = log
			raw := readBody(t, postSOAP(t, h, writeBody("true", `<Options ReturnItemTime="true" ReturnDiagnosticInfo="true"/>`, writeItem("A", intValue))))
			items := decodeResponseFrom[wire.WriteResponse](t, raw).RItemList.Items
			if len(items) != 1 || !items[0].ResultID.IsZero() {
				t.Fatalf("got %s, want one item without a ResultID: it was written", raw)
			}
			if logged := strings.Join(log.Lines(), "\n"); !strings.Contains(logged, tc.log) {
				t.Errorf("the log lacks %q: %s", tc.log, logged)
			}
		})
	}
}

// TestClientTexts_HaveNoPackageNames: "xmlda: " and "subscription: " mean
// nothing to a client.
func TestClientTexts_HaveNoPackageNames(t *testing.T) {
	unencodable := backend.ItemSample{Value: xmlda.NewString("a\x00"), Quality: xmlda.NewGoodQuality(), Timestamp: testEpoch}
	item := func(op, attr string) string {
		return opElement(op, attr, diagOptions+`<ItemList>`+writeItem("A", intValue)+writeItem("B", intValue)+`</ItemList>`)
	}
	for name, tc := range map[string]struct {
		body string
		cfg  Config
		want string
	}{
		"Read":                   {item("Read", ""), Config{}, "cannot be represented: the value is not"},
		"Subscribe":              {item("Subscribe", `ReturnValuesOnReply="true"`), Config{}, "cannot be represented: the value is not"},
		"Write":                  {item("Write", `ReturnValuesOnReply="true"`), Config{}, "cannot be represented: the value is not"},
		"too many items":         {item("Subscribe", ""), Config{MaxTotalSubscribedItems: 1, MaxItemsPerSubscription: -1}, "maximum number of subscribed items"},
		"too many subscriptions": {item("Subscribe", ""), Config{MaxConcurrentSubscriptions: 1}, "maximum number of concurrent subscriptions"},
	} {
		t.Run(name, func(t *testing.T) {
			be, _, _ := newRWBackend(t)
			be.Reader, be.Writer = sampleReader{unencodable}, outcomeWriter{}
			h := newTestHandler(t, be, tc.cfg, clock.Real{})
			raw := readBody(t, postSOAP(t, h, tc.body))
			if tc.cfg.MaxConcurrentSubscriptions == 1 { // the first one fills it
				raw = readBody(t, postSOAP(t, h, tc.body))
			}
			if !strings.Contains(raw, tc.want) {
				t.Errorf("%q is not in %s", tc.want, raw)
			}
			for _, name := range []string{"xmlda: ", "subscription: ", "server: "} {
				if strings.Contains(raw, name) {
					t.Errorf("%q is in %s", name, raw)
				}
			}
		})
	}
}

// TestWrite_UnknownOutcomeIsSaid: if the backend panics, or its results
// cannot be told apart, nobody knows what was written. That is the same
// uncertainty as after a timeout, and the client needs the same hint.
func TestWrite_UnknownOutcomeIsSaid(t *testing.T) {
	for name, tc := range map[string]struct {
		write funcWriter
		fault bool
	}{
		"panic": {func(context.Context, []backend.WriteRequestItem) (writeResults, error) { panic("half way through") }, true},
		"one result too few": {func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
			return make(writeResults, len(items)-1), nil
		}, false},
	} {
		for _, timeout := range []string{"", "BackendTimeout"} {
			t.Run(name+timeout, func(t *testing.T) {
				be, _, _ := newRWBackend(t)
				be.Writer = tc.write
				cfg := Config{BackendTimeout: -1}
				if timeout != "" {
					cfg.BackendTimeout = eventually
				}
				h := newTestHandler(t, be, cfg, clock.Real{})
				metrics, log := newCauseMetrics(), &recordingLogger{}
				h.metrics, h.log = metrics, log
				raw := readBody(t, postSOAP(t, h, writeBody("true", diagOptions, writeItem("A", intValue)+writeItem("B", intValue))))
				if !strings.Contains(raw, "E_FAIL") || !strings.Contains(raw, writeOutcomeUnknown) || strings.Contains(raw, "half way") {
					t.Errorf("want E_FAIL and the hint: %s", raw)
				}
				if tc.fault {
					if n := metrics.count("Write:panic"); n != 1 || !strings.Contains(strings.Join(log.Lines(), "\n"), "half way through") {
						t.Errorf("the panic was counted %d times, want 1; log %s", n, strconv.Quote(strings.Join(log.Lines(), "\n")))
					}
					return
				}
				for _, iv := range decodeResponseFrom[wire.WriteResponse](t, raw).RItemList.Items {
					if iv.ResultID != xmlda.ErrFail || !strings.Contains(deref(iv.DiagnosticInfo), "may or may not have been written") {
						t.Errorf("item %+v, want E_FAIL and the hint", iv)
					}
				}
			})
		}
	}
}
