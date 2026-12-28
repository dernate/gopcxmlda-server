package server

import (
	"context"
	"strings"
	"testing"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// TestWrite_UnencodableValueIsStillASuccess: whether what cannot be encoded is
// the value or the quality, comes from the backend's own report or from the read,
// and is found by the check or only by the encoder: the items have been written,
// and a client told E_FAIL would write them again.
func TestWrite_UnencodableValueIsStillASuccess(t *testing.T) {
	good := goodSample(xmlda.NewInt32(7))
	value, quality := good, good
	value.Value = duration("secret-garbage")
	quality.Quality = xmlda.NewQuality("secret quality", xmlda.LimitNone, 0)
	for name, bad := range map[string]backend.ItemSample{"value": value, "quality": quality} {
		for _, reported := range []bool{true, false} {
			for _, checked := range []bool{true, false} {
				t.Run(name+map[bool]string{true: ", reported", false: ", read"}[reported]+map[bool]string{true: "", false: ", unnoticed"}[checked], func(t *testing.T) {
					if !checked {
						defer func(f func(*xmlda.Value) error) { checkEncodable = f }(checkEncodable)
						checkEncodable = func(*xmlda.Value) error { return nil }
					}
					sample := func(name string) backend.ItemSample {
						if name == "bad" {
							return bad
						}
						return good
					}
					writes := 0
					be := backend.Backend{Status: newTestStatus(),
						Writer: funcWriter(func(_ context.Context, items []backend.WriteRequestItem) (writeResults, error) {
							writes++
							out := make(writeResults, len(items))
							for i, it := range items {
								if s := sample(it.Ref.ItemName); reported {
									out[i].Value = backend.WriteOutcome{Value: &s.Value, Quality: &s.Quality, Timestamp: &s.Timestamp}
								}
							}
							return out, nil
						}),
						Reader: funcReader(func(_ context.Context, items []backend.ReadRequestItem) (readResults, error) {
							out := make(readResults, len(items))
							for i, it := range items {
								out[i].Value = sample(it.Ref.ItemName)
							}
							return out, nil
						})}
					h, log := newLoggedHandler(t, be)
					resp := postSOAP(t, h, writeBody("true", diagOptions, writeItem("bad", intValue)+writeItem("fine", intValue)))
					got := decodeResponse[wire.WriteResponse](t, resp)
					if len(got.Errors) != 0 || len(got.RItemList.Items) != 2 || writes != 1 {
						t.Fatalf("%d writes, Errors %+v, %d items", writes, got.Errors, len(got.RItemList.Items))
					}
					for _, iv := range got.RItemList.Items {
						if !iv.ResultID.IsZero() {
							t.Errorf("%s: ResultID %v for an item that was written", iv.ItemName, iv.ResultID)
						}
					}
					iv := got.RItemList.Items[0]
					if d := deref(iv.DiagnosticInfo); iv.Value != nil || !strings.Contains(d, "the item was written, but") || strings.Contains(d, "secret") {
						t.Errorf("got %+v, want no value and the reason", iv)
					}
					if len(log.Lines()) == 0 {
						t.Error("nothing is logged")
					}
					if checked && got.RItemList.Items[1].Value == nil {
						t.Error("the value of the other item is missing")
					}
				})
			}
		}
	}
}
