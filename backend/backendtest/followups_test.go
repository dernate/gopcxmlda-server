package backendtest

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestSuite_CatchesAnItemWhoseTypeFollowsAWriteThatIsAppliedLate: the type is
// still the old one when the Write returns.
func TestSuite_CatchesAnItemWhoseTypeFollowsAWriteThatIsAppliedLate(t *testing.T) {
	shortWaits(t)
	applyWait = 600 * time.Millisecond // twice what a write is late by
	d := newDev()
	d.anyTyp, d.apply = true, 300*time.Millisecond
	f := d.fix(xmlda.NewFloat64(2.5), false)
	if _, ok := os.LookupEnv(childCase); ok {
		testWriteKeepsType(t, f)
		return
	}
	out := output(t, "late")
	if !strings.Contains(out, "--- FAIL") || !strings.Contains(out, "the item is of the type string") {
		t.Errorf("the check accepted an item that changes its type some time after the Write:\n%s", out)
	}
}

// TestSuite_HintsAtAnyType: whoever means an item to take every type is told
// how to say so.
func TestSuite_HintsAtAnyType(t *testing.T) {
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		d := newDev()
		d.anyTyp = true
		testWriteKeepsType(t, d.fix(xmlda.NewFloat64(2.5), false))
		return
	}
	if out := output(t, "any"); !strings.Contains(out, "declares its dataType as xsd:anyType") {
		t.Errorf("the failure does not say what an item of any type declares:\n%s", out)
	}
}

// TestSuite_NotesThatTheValueWrittenIsTheOneThere: a WriteValue that the item
// has already cannot show a change, whether it is a scalar or an array, which
// ConvertTo does not convert.
func TestSuite_NotesThatTheValueWrittenIsTheOneThere(t *testing.T) {
	array := xmlda.NewArrayValue(xmlda.NewFloat64Array([]float64{1, 2}))
	for name, v := range map[string]xmlda.Value{"scalar": xmlda.NewFloat64(3), "array": array} {
		t.Run(name, func(t *testing.T) {
			if _, ok := os.LookupEnv(childCase); ok {
				shortWaits(t)
				d := newDev()
				d.v, d.anyTyp = v, v.Equal(array)
				testWatchEvents(t, d.fix(v, true))
				return
			}
			if out := output(t, name); !strings.Contains(out, "that is the value written; choose another") {
				t.Errorf("no NOTE that the WriteValue is the item's value:\n%s", out)
			}
		})
	}
}

// TestSuite_UsesTheRightArticle before the name of a type.
func TestSuite_UsesTheRightArticle(t *testing.T) {
	if _, ok := os.LookupEnv(childCase); ok {
		shortWaits(t)
		d := newDev()
		d.v, d.anyTyp = xmlda.NewString("a"), true // what is written then is an int
		testWriteKeepsType(t, d.fix(xmlda.NewString("b"), false))
		return
	}
	if out := output(t, "int"); !strings.Contains(out, "Write of an int ") {
		t.Errorf("the message about a Write of an int:\n%s", out)
	}
}
