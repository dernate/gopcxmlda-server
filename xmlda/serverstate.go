package xmlda

// ServerState reflects the server's overall operating condition (§3.1.7).
type ServerState string

// Standard ServerState values.
const (
	ServerStateRunning   ServerState = "running"
	ServerStateFailed    ServerState = "failed"
	ServerStateNoConfig  ServerState = "noConfig"
	ServerStateSuspended ServerState = "suspended"
	ServerStateTest      ServerState = "test"
	ServerStateCommFault ServerState = "commFault"
)
