package server

import (
	"context"
	"errors"

	"github.com/dernate/gopcxmlda-server/backend"
	"github.com/dernate/gopcxmlda-server/internal/wire"
	"github.com/dernate/gopcxmlda-server/xmlda"
)

// writtenValue is what a Write reply reports about the value of one item.
// The zero writtenValue is an item that has none to report, because no
// value was asked for or because the write failed.
type writtenValue struct {
	sample backend.ItemSample
	have   bool
	// code qualifies the value. It is a success code, which the result of
	// the write takes precedence over, or E_WRITEONLY, which replaces that
	// result.
	code xmlda.ErrorCode
	// problem says why there is no value although there should be one, or what
	// else the client does not get.
	problem string
}

// valuesAfterWrite returns the values for the reply of a Write with
// ReturnValuesOnReply: for each item what "would be returned by the server
// to the client if the client had performed a read request directly after
// the write request" (§3.4.1, p.52).
//
// That takes a read, "after all writes complete" (p.51), unless the backend
// itself reported the complete outcome of the write — value, quality and
// timestamp. If it reported only some of them, the others are not known, and
// mixing them with what a read returns would describe a state the item never
// had. An item whose write failed is not read: "Values are never returned if
// the Write fails."
//
// Nothing that goes wrong here changes the result of a write. The items are
// written by now, and a client told otherwise would write them again. The
// E_WRITEONLY of a write-only item is not such a case: it means that the
// value "may not be read from or returned as part of a write response"
// (§3.1.9, p.38), and p.52 requires it.
//
// The error is that of replyValues.next; what is returned with it is not ready
// to be sent.
func (h *Handler) valuesAfterWrite(ctx context.Context, reply *replyValues, refs []backend.ItemRef, written []wire.ItemValue, results []backend.Result[backend.WriteOutcome]) ([]writtenValue, error) {
	values := make([]writtenValue, len(results))
	var reqs []backend.ReadRequestItem
	var idx []int
	for i, res := range results {
		out := res.Value
		switch {
		case !hasUsableValue(res.ResultID):
		case out.Value != nil && out.Quality != nil && out.Timestamp != nil:
			values[i] = writtenValue{have: true,
				sample: backend.ItemSample{Value: *out.Value, Quality: *out.Quality, Timestamp: *out.Timestamp}}
		default:
			// MaxAge 0: a cached value may be the one from before.
			reqs = append(reqs, backend.ReadRequestItem{Ref: refs[i]})
			idx = append(idx, i)
		}
	}
	if len(reqs) > 0 {
		for j, res := range h.readBack(ctx, reqs) {
			values[idx[j]] = res
		}
	}
	for i := range values {
		if err := reply.next(); err != nil {
			return values, err
		}
		if values[i].have && requestDeadlineExpired(ctx) {
			values[i] = writtenValue{problem: "the item was written, but the RequestDeadline passed before its value was ready to be sent"}
		}
		h.finishWrittenValue(reply, &values[i], refs[i], written[i].Value)
	}
	return values, nil
}

// readBack reads the items just written, and returns one entry for each of
// reqs whatever happens.
func (h *Handler) readBack(ctx context.Context, reqs []backend.ReadRequestItem) []writtenValue {
	values := make([]writtenValue, len(reqs))
	results, err := h.readRecovered(ctx, reqs)
	if err != nil {
		log := h.log.Error
		if requestDeadlineExpired(ctx) || errors.Is(ctx.Err(), context.Canceled) {
			log = h.log.Debug // the client's doing: it is told, or has hung up
		}
		log("the items could not be read back after a write; replying without their values",
			"operation", "Write", "items", len(reqs), "error", err.Error())
		for i := range values {
			values[i].problem = "the item was written, but could not be read back"
		}
		return values
	}
	failed := 0
	var first xmlda.ErrorCode
	for i, res := range checkedResults(h, "Write", results, len(reqs)) {
		code, replaced := h.sendableCode("item ResultID", reqs[i].Ref.ItemName, res.ResultID)
		res.ResultID = code
		if hasUsableValue(res.ResultID) {
			values[i] = writtenValue{sample: res.Value, have: true, code: res.ResultID}
			if replaced {
				values[i].problem = impossibleCode
			}
			continue
		}
		if res.ResultID == xmlda.ErrWriteOnly {
			values[i] = writtenValue{sample: res.Value, code: res.ResultID,
				problem: joinDiagnostics("the item was written, but is write-only", res.DiagnosticInfo)}
			continue
		}
		if failed++; failed == 1 {
			first = res.ResultID
		}
		values[i].problem = joinDiagnostics("the item was written, but reading it back failed with "+res.ResultID.Local, res.DiagnosticInfo)
	}
	if failed > 0 {
		h.log.Warn("items could not be read back after a write; replying without their values",
			"operation", "Write", "items", failed, "firstResult", first.Local)
	}
	return values
}

// readRecovered calls Reader.Read and turns a panic into an error.
// ServeHTTP would answer it with a fault, which says that the operation
// failed entirely.
func (h *Handler) readRecovered(ctx context.Context, reqs []backend.ReadRequestItem) (results []backend.Result[backend.ItemSample], err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer func() {
		if rec := recover(); rec != nil {
			h.logPanic("Write", rec)
			err = errBackendPanicked
		}
	}()
	return observeBackend(ctx, h, "Read", h.cfg.BackendTimeout, func(ctx context.Context) ([]backend.Result[backend.ItemSample], error) {
		return h.backend.Reader.Read(ctx, reqs)
	})
}

// finishWrittenValue brings the value into the form the reply needs, or
// removes it if no reply can carry it.
func (h *Handler) finishWrittenValue(reply *replyValues, v *writtenValue, ref backend.ItemRef, written *xmlda.Value) {
	if !v.have {
		return
	}
	// "The data type of the returned value(s) shall match the data type of
	// the value(s) being supplied in the Write request" (§3.4.2, p.54). A
	// value that does not fit that type goes out as the backend has it: it
	// carries its own type, and the write it reports did succeed.
	if written != nil && valueIsSent(v.sample) {
		typ := written.TypeName()
		if !reply.mayConvert(&v.sample.Value, typ) {
			// The check below does not look at the value either.
		} else if converted, ok := coerceToReqType(v.sample.Value, &typ); ok {
			v.sample.Value = converted
		}
	}
	if what, err := reply.unencodable(&v.sample); errors.Is(err, errNotLookedAt) {
		*v = writtenValue{problem: "the item was written, but its value is not returned: it would take too much work"}
	} else if err != nil {
		h.logItemProblem(h.log.Error, "written "+what, subjectOf(ref), "the backend's "+what+" for a written item cannot be encoded; replying without it",
			"itemPath", ref.ItemPath, "itemName", ref.ItemName, "error", err.Error())
		*v = writtenValue{problem: "the item was written, but its " + what + " cannot be represented: " + wire.ClientErrorText(err)}
	}
}

// joinDiagnostics joins the parts of a DiagnosticInfo that are not blank.
func joinDiagnostics(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + ": " + b
}
