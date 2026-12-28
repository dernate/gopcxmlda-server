package server

import (
	"testing"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

func TestRequiresFault(t *testing.T) {
	cases := []struct {
		op        string
		state     xmlda.ServerState
		wantFault bool
	}{
		{"GetStatus", xmlda.ServerStateFailed, false},
		{"Read", xmlda.ServerStateFailed, true},
		{"Write", xmlda.ServerStateFailed, true},
		{"Browse", xmlda.ServerStateFailed, true},
		{"Read", xmlda.ServerStateSuspended, true},
		{"Write", xmlda.ServerStateSuspended, true},
		{"Subscribe", xmlda.ServerStateSuspended, true},
		{"Browse", xmlda.ServerStateSuspended, false},
		{"GetProperties", xmlda.ServerStateSuspended, false},
		{"Read", xmlda.ServerStateNoConfig, true},
		{"Read", xmlda.ServerStateRunning, false},
		{"Read", xmlda.ServerStateTest, false},
		{"Read", xmlda.ServerStateCommFault, false},
	}
	for _, tc := range cases {
		fault, code := DefaultRequiresFault(tc.op, tc.state)
		if fault != tc.wantFault {
			t.Fatalf("RequiresFault(%q, %q) = %v, want %v", tc.op, tc.state, fault, tc.wantFault)
		}
		if fault && code != xmlda.ErrServerState {
			t.Fatalf("RequiresFault(%q, %q): got code %v, want xmlda.ErrServerState", tc.op, tc.state, code)
		}
	}
}
