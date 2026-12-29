package server

import (
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

func newErr(cfg Config) error {
	h, err := New(Deps{Backend: amplifyingBackend()}, cfg)
	if err == nil {
		h.BeginShutdown()
	}
	return err
}

// TestConfig_NegativeValues goes through every numeric field there is. A
// negative value either is documented to switch the limit off, or it is
// refused; it must not silently become the default. A field added to
// Config fails here until that has been decided for it.
func TestConfig_NegativeValues(t *testing.T) {
	off := map[string]bool{
		"MaxItemsPerRequest": true, "MaxItemsPerSubscription": true, "MaxConcurrentSubscriptions": true,
		"MaxIdentifierLength": true, "MaxResponseBytes": true, "MaxBufferedBytes": true, "MaxElementDepth": true,
		"MaxConcurrentPolledRefresh": true, "BackendTimeout": true, "MaxBrowseElements": true,
		"MaxTotalSubscribedItems": true, "MaxTotalBufferedSamples": true, "MaxConcurrentRequests": true,
		"MinSamplingRate": true, "MaxSubscriptionPingRate": true, "MaxConcurrentBackendCalls": true,
		"ContinuationPointTTL": true, "StatusCacheTTL": true, "BodyReadTimeout": true, "ResponseWriteTimeout": true,

		"MaxRequestBodyBytes": false, "RequestTimeout": false, "MaxPolledRefreshWait": false,
		"MaxConcurrentPolls": false, "ReapInterval": false, "ReapGraceMultiplier": false,
		"DefaultSubscriptionPingRate": false, "DefaultSamplingRate": false, "MaxBufferedSamplesPerItem": false,
		"PollTimeout": false, "ReadHeaderTimeout": false, "ReadTimeout": false, "IdleTimeout": false,
	}
	defaults := reflect.ValueOf(Config{}.WithDefaults())
	for _, f := range reflect.VisibleFields(reflect.TypeFor[Config]()) {
		var cfg Config
		switch v := reflect.ValueOf(&cfg).Elem().FieldByIndex(f.Index); {
		case v.CanInt():
			v.SetInt(-1)
		case v.CanFloat():
			v.SetFloat(-1)
		default:
			continue // switches, hooks and lists
		}
		if f.Name == "MaxResponseBytes" {
			cfg.MaxBufferedBytes = -1 // the one goes only with the other
		}
		meansOff, decided := off[f.Name]
		if !decided {
			t.Errorf("%s: what does a negative value mean?", f.Name)
			continue
		}
		if defaults.FieldByIndex(f.Index).IsZero() {
			t.Errorf("%s: WithDefaults leaves zero", f.Name)
		}
		err := newErr(cfg)
		if meansOff && err != nil {
			t.Errorf("%s: -1 means off, but: %v", f.Name, err)
		}
		if !meansOff && (err == nil || !strings.Contains(err.Error(), "Config."+f.Name)) {
			t.Errorf("%s: -1 has no meaning, but New returned %v", f.Name, err)
		}
	}
}

func TestConfig_Contradictions(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    Config
		fields string // that the error names; "" for a valid Config
	}{
		"long polls can take every slot":     {Config{MaxConcurrentRequests: 10, MaxConcurrentPolledRefresh: 50}, "MaxConcurrentPolledRefresh MaxConcurrentRequests"},
		"and exactly every slot":             {Config{MaxConcurrentRequests: 10, MaxConcurrentPolledRefresh: 10}, "MaxConcurrentPolledRefresh MaxConcurrentRequests"},
		"one slot for everything":            {Config{MaxConcurrentRequests: 1}, "MaxConcurrentPolledRefresh MaxConcurrentRequests"},
		"one slot, on purpose":               {Config{MaxConcurrentRequests: 1, MaxConcurrentPolledRefresh: -1}, ""},
		"two slots":                          {Config{MaxConcurrentRequests: 2}, ""},
		"one slot is left":                   {Config{MaxConcurrentRequests: 10, MaxConcurrentPolledRefresh: 9}, ""},
		"polls limited, requests not":        {Config{MaxConcurrentRequests: -1, MaxConcurrentPolledRefresh: 50}, ""},
		"headers get longer than everything": {Config{ReadTimeout: time.Second, ReadHeaderTimeout: 2 * time.Second}, "ReadHeaderTimeout ReadTimeout"},
		"a short ReadTimeout alone":          {Config{ReadTimeout: time.Second}, ""},
		"reaped before the ping is due":      {Config{ReapGraceMultiplier: 0.5}, "ReapGraceMultiplier"},
		"reaped when the ping is due":        {Config{ReapGraceMultiplier: 1}, ""},
		"grace is no number":                 {Config{ReapGraceMultiplier: math.NaN()}, "ReapGraceMultiplier"},
		"never reaped":                       {Config{ReapGraceMultiplier: math.Inf(1)}, "ReapGraceMultiplier"},
		"budget below one large response":    {Config{MaxBufferedBytes: 32 << 20}, "MaxBufferedBytes MaxRequestBodyBytes MaxResponseBytes"},
		"budget for exactly one request":     {Config{MaxBufferedBytes: 100, MaxRequestBodyBytes: 20, MaxResponseBytes: 40}, ""},
		"budget one byte too small":          {Config{MaxBufferedBytes: 99, MaxRequestBodyBytes: 20, MaxResponseBytes: 40}, "MaxBufferedBytes"},
		"responses unlimited, budget not":    {Config{MaxResponseBytes: -1}, "MaxResponseBytes MaxBufferedBytes"},
		"the same, budget chosen":            {Config{MaxResponseBytes: -1, MaxBufferedBytes: 1 << 40}, "MaxResponseBytes MaxBufferedBytes"},
		"neither limited":                    {Config{MaxResponseBytes: -1, MaxBufferedBytes: -1}, ""},
		"limits raised, default budget":      {Config{MaxRequestBodyBytes: 1 << 30, MaxResponseBytes: 1 << 40}, ""},
		"limits beyond all measure":          {Config{MaxRequestBodyBytes: math.MaxInt64, MaxResponseBytes: math.MaxInt64}, ""},
		"one subscription above the total":   {Config{MaxItemsPerSubscription: 50, MaxTotalSubscribedItems: 49}, "MaxItemsPerSubscription MaxTotalSubscribedItems"},
		"one subscription is the total":      {Config{MaxItemsPerSubscription: 50, MaxTotalSubscribedItems: 50}, ""},
		"a small total alone":                {Config{MaxTotalSubscribedItems: 5}, ""},
		"no limit but the total":             {Config{MaxItemsPerSubscription: -1, MaxTotalSubscribedItems: 5}, ""},
		"no total":                           {Config{MaxItemsPerSubscription: 5, MaxTotalSubscribedItems: -1}, ""},
		"default sampling too fast":          {Config{MinSamplingRate: 2 * time.Second}, "MinSamplingRate DefaultSamplingRate"},
		"default sampling as fast as can be": {Config{MinSamplingRate: time.Second}, ""},
		"a fast default alone":               {Config{DefaultSamplingRate: time.Millisecond}, ""},
		"default ping above the longest":     {Config{MaxSubscriptionPingRate: 59 * time.Second}, "DefaultSubscriptionPingRate MaxSubscriptionPingRate"},
		"default ping is the longest":        {Config{MaxSubscriptionPingRate: time.Minute}, ""},
		"a long default ping alone":          {Config{DefaultSubscriptionPingRate: 48 * time.Hour}, ""},
		"all problems at once":               {Config{RequestTimeout: -1, IdleTimeout: -1, ReapGraceMultiplier: 0.5}, "RequestTimeout IdleTimeout ReapGraceMultiplier"},
	} {
		t.Run(name, func(t *testing.T) {
			err := newErr(tc.cfg)
			if tc.fields == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			for _, f := range strings.Fields(tc.fields) {
				if !strings.Contains(err.Error(), "Config."+f) {
					t.Errorf("%q does not name %s", err, f)
				}
			}
		})
	}
	small := Config{MaxTotalSubscribedItems: 5, DefaultSamplingRate: time.Millisecond, DefaultSubscriptionPingRate: 48 * time.Hour}.WithDefaults()
	if small.MaxItemsPerSubscription != 5 || small.MinSamplingRate != time.Millisecond || small.MaxSubscriptionPingRate != 48*time.Hour {
		t.Errorf("defaults do not make room for each other: %d, %v, %v", small.MaxItemsPerSubscription, small.MinSamplingRate, small.MaxSubscriptionPingRate)
	}
	if d := (Config{ReadTimeout: time.Second}).WithDefaults(); d.ReadHeaderTimeout != time.Second {
		t.Errorf("ReadHeaderTimeout defaults to %v beside a ReadTimeout of 1s", d.ReadHeaderTimeout)
	}
}

// TestLongPoll_OutlastsEveryTimeout shows why no timeout is checked against
// MaxPolledRefreshWait: none of them runs while a poll waits, whatever
// combination is configured, with and without TLS.
func TestLongPoll_OutlastsEveryTimeout(t *testing.T) {
	// ReadHeaderTimeout covers the TLS handshake too, which on a loaded
	// machine takes a while: long enough for it, and the poll still longer
	// than every timeout.
	const short, wait = 5 * time.Second, 7 * time.Second
	cert, pool := testCertificate(t)
	for name, cfg := range map[string]Config{
		"all": {ReadHeaderTimeout: short, ReadTimeout: short, IdleTimeout: short, BodyReadTimeout: short,
			ResponseWriteTimeout: short, RequestTimeout: short, BackendTimeout: short},
		"ReadTimeout alone, not replaced for the body": {ReadTimeout: short, BodyReadTimeout: -1, ResponseWriteTimeout: -1},
	} {
		for _, proto := range []string{"http", "https"} {
			t.Run(name+"/"+proto, func(t *testing.T) {
				t.Parallel()
				r := newTestReader()
				r.Set(backend.ItemRef{ItemName: "A"}, xmlda.NewInt32(1))
				srv, err := NewServer("", Deps{Backend: backend.Backend{Status: newTestStatus(), Reader: r}}, cfg)
				if err != nil {
					t.Fatal(err)
				}
				tr := &http.Transport{ForceAttemptHTTP2: true}
				if proto == "https" {
					srv.TLSConfig = tlsConfig(cert)
					tr.TLSClientConfig = tlsClientConfig(pool)
				}
				addr, _ := serve(t, srv)
				client := &http.Client{Transport: tr, Timeout: eventually}
				post := func(body string) *http.Response {
					t.Helper()
					resp, err := client.Post(proto+"://"+addr+"/", "text/xml", strings.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					return resp
				}
				handle := decodeResponseBody[wire.SubscribeResponse](t, post(subscribeRequestBody("A", "h", true))).ServerSubHandle
				start := time.Now()
				hold := start.UTC().Format(time.RFC3339Nano)
				decodeResponseBody[wire.SubscriptionPolledRefreshResponse](t,
					post(polledRefreshRequestBody(handle, hold, int(wait/time.Millisecond), false)))
				if took := time.Since(start); took < wait {
					t.Errorf("the poll ended after %v, want the full %v", took, wait)
				}
			})
		}
	}
}
