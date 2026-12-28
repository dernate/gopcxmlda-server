package subscription

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/clock/clocktest"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// Whoever knows a ServerSubHandle can poll and cancel the subscription
// (§3.5.2, p.59 has the server make it up, and §3.6 and §3.7 ask for nothing
// else), so it has to be one that cannot be guessed.

// handleOf subscribes to one item and returns the handle.
func handleOf(t *testing.T, m *Manager) Handle {
	t.Helper()
	return createOneItem(t, m, backend.ItemRef{ItemName: "Item1"}, time.Hour, false)
}

func handleManager(t *testing.T) *Manager {
	t.Helper()
	r := newFakeReader()
	r.Set(backend.ItemRef{ItemName: "Item1"}, xmlda.NewInt32(1))
	m := newTestManager(r, clocktest.New(testEpoch), longPollCfg())
	t.Cleanup(func() { shutdownManager(t, m) })
	return m
}

// replaceRandom makes src the source of crypto/rand until the test ends.
func replaceRandom(t *testing.T, src interface{ Read([]byte) (int, error) }) {
	t.Helper()
	old := rand.Reader
	rand.Reader = src
	t.Cleanup(func() { rand.Reader = old })
}

// TestHandle_Is128BitsOfCryptoRand: a handle is 16 bytes of crypto/rand, all
// of them, and nothing else, neither a counter nor the time.
func TestHandle_Is128BitsOfCryptoRand(t *testing.T) {
	m := handleManager(t)
	source := []byte("0123456789abcdefFEDCBA9876543210")
	replaceRandom(t, bytes.NewReader(source))
	for _, want := range [][]byte{source[:16], source[16:]} {
		if got := handleOf(t, m); got != Handle(hex.EncodeToString(want)) {
			t.Errorf("handle %q, want the hex of %q", got, want)
		}
	}
}

// TestHandle_NoneFollowsFromAnother: of many handles no two are alike, and no
// place in them keeps a digit or runs through only some of them.
func TestHandle_NoneFollowsFromAnother(t *testing.T) {
	m := handleManager(t)
	const n = 500
	form := regexp.MustCompile(`^[0-9a-f]{32}$`)
	seen := map[Handle]bool{}
	var digits [32]map[byte]bool
	for i := range digits {
		digits[i] = map[byte]bool{}
	}
	for range n {
		h := handleOf(t, m)
		if !form.MatchString(string(h)) || seen[h] {
			t.Fatalf("handle %q: not 128 bits in hex, or given out before", h)
		}
		seen[h] = true
		for i := range digits {
			digits[i][h[i]] = true
		}
	}
	// A digit of 16 is missed by all n with a probability of (15/16)^500,
	// about 1e-14.
	for i, d := range digits {
		if len(d) != 16 {
			t.Errorf("place %d of %d handles has only %d different digits", i, n, len(d))
		}
	}
}

// TestHandle_WithoutRandomnessThereIsNone: if the source of randomness fails,
// crypto/rand ends the process; there is no handle made of something else.
func TestHandle_WithoutRandomnessThereIsNone(t *testing.T) {
	const child = "SUBSCRIPTION_NO_RANDOM"
	if os.Getenv(child) != "" {
		m := handleManager(t)
		replaceRandom(t, iotest.ErrReader(errors.New("no entropy")))
		res, err := m.Create(context.Background(), CreateRequest{Items: []CreateItemRequest{
			{Ref: backend.ItemRef{ItemName: "Item1"}, RequestedSamplingRate: time.Hour}}})
		t.Logf("got a handle without randomness: %q, %v", res.Handle, err)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), child+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "got a handle") || !strings.Contains(string(out), "no entropy") {
		t.Errorf("want the process to end over the failing source; error %v, output:\n%.2000s", err, out)
	}
}
