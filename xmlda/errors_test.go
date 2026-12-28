package xmlda

import "testing"

func TestErrorCode_IsErrorIsSuccess(t *testing.T) {
	cases := []struct {
		code        ErrorCode
		wantError   bool
		wantSuccess bool
	}{
		{ErrFail, true, false},
		{ErrUnknownItemName, true, false},
		{SuccessClamp, false, true},
		{SuccessDataQueueOverflow, false, true},
		{ErrorCode{}, false, false}, // zero value: neither
	}
	for _, tc := range cases {
		if got := tc.code.IsError(); got != tc.wantError {
			t.Fatalf("%v: IsError() = %v, want %v", tc.code, got, tc.wantError)
		}
		if got := tc.code.IsSuccess(); got != tc.wantSuccess {
			t.Fatalf("%v: IsSuccess() = %v, want %v", tc.code, got, tc.wantSuccess)
		}
	}
}

func TestErrorCode_IsZero(t *testing.T) {
	var zero ErrorCode
	if !zero.IsZero() {
		t.Fatalf("zero value should report IsZero")
	}
	if ErrFail.IsZero() {
		t.Fatalf("ErrFail should not report IsZero")
	}
}

func TestStandardCodes_AllInOPCNamespace(t *testing.T) {
	codes := []ErrorCode{
		ErrAccessDenied, ErrBadType, ErrBusy, ErrFail, ErrInvalidContinuationPoint, ErrInvalidFilter,
		ErrInvalidHoldTime, ErrInvalidItemID, ErrInvalidItemName, ErrInvalidItemPath, ErrInvalidPID,
		ErrNoSubscription, ErrNotSupported, ErrOutOfMemory, ErrRange, ErrReadOnly, ErrServerState,
		ErrTimedOut, ErrUnknownItemName, ErrUnknownItemPath, ErrWriteOnly,
		SuccessClamp, SuccessDataQueueOverflow, SuccessUnsupportedRate,
	}
	for _, c := range codes {
		if c.Space != Namespace {
			t.Fatalf("%s: expected namespace %s, got %s", c.Local, Namespace, c.Space)
		}
		if StandardErrorText(c) == "" {
			t.Fatalf("%s: expected non-empty standard text", c.Local)
		}
	}
}

func TestStandardErrorText_UnknownCodeReturnsEmpty(t *testing.T) {
	vendorCode := ErrorCode{QName{Space: "http://example.com/vendor", Local: "E_WEIRD"}}
	if got := StandardErrorText(vendorCode); got != "" {
		t.Fatalf("expected empty text for a vendor code, got %q", got)
	}
}
