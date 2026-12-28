package server

import "github.com/dernate/gopcxmlda-server/xmlda"

// DefaultRequiresFault is what Config.RequiresFault is if not set. It reports
// whether, given the server's current state, the
// named operation must be rejected with a whole-operation SOAP fault
// before any backend call is made (REQ-SERVER-002, §2.6 p.21):
// xmlda.ServerStateFailed rejects every operation except GetStatus;
// xmlda.ServerStateSuspended/NoConfig reject the three data operations (Read,
// Write, Subscribe). op is the operation's local name, e.g. "Read" —
// which is what Config.RequiresFault gets.
func DefaultRequiresFault(op string, state xmlda.ServerState) (bool, xmlda.ErrorCode) {
	switch state {
	case xmlda.ServerStateFailed:
		if op != "GetStatus" {
			return true, xmlda.ErrServerState
		}
	case xmlda.ServerStateSuspended, xmlda.ServerStateNoConfig:
		switch op {
		case "Read", "Write", "Subscribe":
			return true, xmlda.ErrServerState
		}
	}
	return false, xmlda.ErrorCode{}
}
