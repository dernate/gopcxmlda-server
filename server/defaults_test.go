package server

import (
	"reflect"
	"testing"
	"time"
)

// TestConfig_Defaults is the code's side of the tables of
// docs/server-configuration.md: every field of Config with the default that
// is documented for it. A new field has to be added here, and there.
func TestConfig_Defaults(t *testing.T) {
	const s = time.Second
	want := map[string]any{
		// Sizes of requests and replies.
		"MaxItemsPerRequest":  1000,
		"MaxRequestBodyBytes": int64(4 << 20),
		"MaxIdentifierLength": 1024,
		"MaxElementDepth":     64,
		"MaxResponseBytes":    int64(32 << 20),
		"MaxBufferedBytes":    int64(256 << 20),
		"MaxBrowseElements":   5000,
		// Concurrency.
		"MaxConcurrentRequests":      1024,
		"MaxConcurrentPolledRefresh": 768,
		"MaxConcurrentPolls":         32,
		"MaxConcurrentBackendCalls":  -1,
		// Subscriptions.
		"MaxConcurrentSubscriptions":  10000,
		"MaxItemsPerSubscription":     1000,
		"MaxTotalSubscribedItems":     200000,
		"MaxBufferedSamplesPerItem":   100,
		"MaxTotalBufferedSamples":     1000000,
		"DefaultSamplingRate":         s,
		"MinSamplingRate":             100 * time.Millisecond,
		"DefaultSubscriptionPingRate": 60 * s,
		"MaxSubscriptionPingRate":     24 * time.Hour,
		"ReapInterval":                10 * s,
		"ReapGraceMultiplier":         2.0,
		"MaxPolledRefreshWait":        120 * s,
		"StrictHoldTime":              false,
		// Calls into the backend.
		"RequestTimeout":       30 * s,
		"BackendTimeout":       35 * s, // RequestTimeout + 5 s
		"PollTimeout":          30 * s,
		"StatusCacheTTL":       250 * time.Millisecond,
		"ContinuationPointTTL": 10 * time.Minute,
		// Connections.
		"BodyReadTimeout":      30 * s,
		"ResponseWriteTimeout": 30 * s,
		"ReadHeaderTimeout":    10 * s,
		"ReadTimeout":          30 * s,
		"IdleTimeout":          120 * s,
		// Policy. nil, or false, stands for what is documented.
		"ReadOnly":       false,
		"RequiresFault":  nil,
		"AllowedOrigins": nil,
		"AllowedHosts":   nil,
		"ErrorText":      nil,
	}
	got := reflect.ValueOf(Config{}.WithDefaults())
	for i := range got.NumField() {
		name, field := got.Type().Field(i).Name, got.Field(i)
		value, listed := want[name]
		switch {
		case !listed:
			t.Errorf("Config.%s has no documented default in this table", name)
		case value == nil:
			if !field.IsZero() {
				t.Errorf("Config.%s is set by default", name)
			}
		case !reflect.DeepEqual(field.Interface(), value):
			t.Errorf("Config.%s is %v by default, documented is %v", name, field.Interface(), value)
		}
	}
	if len(want) != got.NumField() {
		t.Errorf("%d defaults for %d fields", len(want), got.NumField())
	}

	// The defaults that depend on another field.
	for name, tc := range map[string]struct {
		set   Config
		field func(Config) any
		want  any
	}{
		"three quarters of the requests": {Config{MaxConcurrentRequests: 100}, func(c Config) any { return c.MaxConcurrentPolledRefresh }, 75},
		"items of one, total if less":    {Config{MaxTotalSubscribedItems: 7}, func(c Config) any { return c.MaxItemsPerSubscription }, 7},
		"fastest rate, default if less":  {Config{DefaultSamplingRate: 50 * time.Millisecond}, func(c Config) any { return c.MinSamplingRate }, 50 * time.Millisecond},
		"longest ping, default if more":  {Config{DefaultSubscriptionPingRate: 48 * time.Hour}, func(c Config) any { return c.MaxSubscriptionPingRate }, 48 * time.Hour},
		"BackendTimeout":                 {Config{RequestTimeout: 2 * s}, func(c Config) any { return c.BackendTimeout }, 7 * s},
		"header timeout, read if less":   {Config{ReadTimeout: 2 * s}, func(c Config) any { return c.ReadHeaderTimeout }, 2 * s},
		"buffered bytes, one request": {Config{MaxResponseBytes: 1 << 30}, func(c Config) any {
			return c.MaxBufferedBytes > 1<<30
		}, true},
	} {
		if got := tc.field(tc.set.WithDefaults()); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
