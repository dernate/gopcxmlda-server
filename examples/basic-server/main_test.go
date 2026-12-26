package main

import (
	"net/netip"
	"testing"
)

// TestListenAddr: the example accepts writes from anyone, and people copy
// it. Being reachable from the network has to be asked for.
func TestListenAddr(t *testing.T) {
	t.Setenv("BASIC_SERVER_ADDR", "")
	addr, err := netip.ParseAddrPort(listenAddr())
	if err != nil || !addr.Addr().IsLoopback() {
		t.Errorf("listens on %q by default, want a loopback address (%v)", listenAddr(), err)
	}
	t.Setenv("BASIC_SERVER_ADDR", ":8080")
	if got := listenAddr(); got != ":8080" {
		t.Errorf("listens on %q, want what BASIC_SERVER_ADDR says", got)
	}
}
