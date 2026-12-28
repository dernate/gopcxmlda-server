package backendtest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// testWriteBadQuality checks that a write whose quality is not good leaves the
// item's value as it is: "In the case of a quality other than Good ... the
// value ... will be ignored by the server" (§3.4.1, p.52). A backend that
// refuses to write a quality is not judged.
func testWriteBadQuality(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	before, ok := readOne(f, f.WritableItem)
	if !ok || !before.Value.IsValid() || before.Value.IsNil() {
		t.Skip("Fixture.WritableItem has no value that could be kept")
	}
	// Some items give each sample the time of the read.
	again, ok := readOne(f, f.WritableItem)
	stamps := !ok || !again.Timestamp.Equal(before.Timestamp)
	marker, ok := placeholder(f.WriteValue, before.Value)
	if !ok {
		t.Skip("there is no value other than the item's to write, to tell whether that was kept")
	}
	q := xmlda.NewQuality(xmlda.QualityUncertain, xmlda.LimitNone, 0)
	if before.Quality.QualityField() == q.QualityField() {
		q = xmlda.NewQuality(xmlda.QualityUncertainSensorNotAccurate, xmlda.LimitNone, 0)
	}
	restore := restoreAfter(t, f)
	// What may still arrive at the item.
	accepted := []backend.WriteRequestItem{{Ref: f.WritableItem, Value: marker, Quality: &q}}
	defer func() { restore(accepted) }()
	got, err := f.Backend.Writer.Write(context.Background(), []backend.WriteRequestItem{accepted[0]})
	if err != nil {
		t.Fatalf("Write with a Quality returned a whole-operation error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("Write returned %d results for 1 item", len(got))
	}
	r := got[0]
	if r.ResultID.IsError() {
		accepted = nil
		t.Skipf("Write of a quality is answered %s, so what it does with the value cannot be checked", r.ResultID.Local)
	}
	var now backend.ItemSample
	var readable, applied bool
	// As long as for a restored value: a device may apply a write late.
	for end := time.Now().Add(2 * applyWait); ; time.Sleep(applyWait / 100) {
		now, readable = readOne(f, f.WritableItem)
		applied = readable && now.Quality.QualityField() == q.QualityField()
		if applied || !time.Now().Before(end) {
			break
		}
	}
	if !readable {
		t.Log("NOTE: Fixture.WritableItem cannot be read, so what was applied cannot be checked")
		return
	}
	if applied {
		accepted = nil
	}
	kept := now.Value.Equal(before.Value)
	switch {
	case !kept && (now.Value.Equal(marker) || r.Value.Clamped):
		if movesByItself(t, f, f.WritableItem, now.Value, "that a write whose quality is not good leaves the value") {
			return
		}
		t.Errorf("a Write of %s with the quality %q replaced the value %s with %s. With a quality other than good, "+
			"the value of a write is a placeholder of the client's that is ignored (§3.4.1, p.52): set quality and "+
			"timestamp, and leave the value.", show(marker), q.QualityField(), show(before.Value), show(now.Value))
	case applied:
	// Something was done, so the write is not one that is still on its way, or
	// one that a device ignores as a whole.
	case !kept || !stamps && !now.Timestamp.Equal(before.Timestamp):
		if !movesByItself(t, f, f.WritableItem, now.Value, "that the quality written is there") {
			t.Errorf("a Write with the quality %q succeeded, but Fixture.WritableItem has the quality %q. Apply the "+
				"quality, or refuse the item with xmlda.ErrNotSupported (REQ-WRITE-003; §3.4.1, p.52).",
				q.QualityField(), now.Quality.QualityField())
		}
	default:
		t.Logf("NOTE: after a successful Write with the quality %q nothing of Fixture.WritableItem has changed; "+
			"the client is told of a write that did not happen", q.QualityField())
	}
}

// placeholder is a value of had's type that is not had, to be written with a
// quality that is not good: write, which the item is known to take, or else
// the zero of the type, as a client would send it (§3.4.1, p.52).
func placeholder(write, had xmlda.Value) (xmlda.Value, bool) {
	if v, err := write.ConvertTo(had.Type()); err == nil {
		write = v
	}
	if !write.Equal(had) {
		return write, true
	}
	for _, zero := range []string{"0", "false", ""} {
		if v, err := xmlda.NewString(zero).ConvertTo(had.Type()); err == nil && !v.Equal(had) {
			return v, true
		}
	}
	return xmlda.Value{}, false
}

// testWriteQualifiers checks that an item takes a quality, a timestamp and
// both, or none of them: "The servers must either support writing none of
// these qualifying attributes, or they must support writing all on a per item
// basis" (§3.4.1, p.52). Only E_NOTSUPPORTED says that it does not.
func testWriteQualifiers(t *testing.T, f Fixture) {
	if f.Backend.Writer == nil {
		t.Skip("Backend has no Writer")
	}
	if f.WritableItem == (backend.ItemRef{}) || !f.WriteValue.IsValid() {
		t.Skip("Fixture.WritableItem/WriteValue not set")
	}
	q := xmlda.NewGoodQuality()
	ts := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	restore := restoreAfter(t, f)
	var written []backend.WriteRequestItem
	defer func() { restore(written) }()
	var taken, refused []string
	for _, w := range []struct {
		name string
		item backend.WriteRequestItem
	}{
		{"a quality", backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue, Quality: &q}},
		{"a timestamp", backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue, Timestamp: &ts}},
		{"both", backend.WriteRequestItem{Ref: f.WritableItem, Value: f.WriteValue, Quality: &q, Timestamp: &ts}},
	} {
		got, err := f.Backend.Writer.Write(context.Background(), []backend.WriteRequestItem{w.item})
		switch {
		case err != nil:
			t.Fatalf("Write with %s returned a whole-operation error: %v", w.name, err)
		case len(got) != 1:
			t.Fatalf("Write returned %d results for 1 item", len(got))
		case got[0].ResultID == xmlda.ErrNotSupported:
			refused = append(refused, w.name)
		case usable(got[0].ResultID):
			taken = append(taken, w.name)
			written = append(written, w.item)
		}
	}
	if len(taken) > 0 && len(refused) > 0 {
		t.Errorf("a Write with %s is accepted, one with %s is E_NOTSUPPORTED. An item takes a quality, a timestamp "+
			"and both, or none of them (§3.4.1, p.52).", strings.Join(taken, " or "), strings.Join(refused, " or "))
	}
}
