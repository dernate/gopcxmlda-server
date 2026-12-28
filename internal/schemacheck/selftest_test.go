//go:build gopcxmlda_capture

// Like those in literals_test.go, this test needs xmllint.

package main

import "testing"

func TestSelfTestCorpus(t *testing.T) {
	t.Chdir("../..")
	if err := selfTest(t.Context(), "testdata/schema/selftest"); err != nil {
		t.Error(err)
	}
}
