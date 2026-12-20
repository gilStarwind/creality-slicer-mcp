//go:build !windows && !darwin

package slicer

import (
	"context"
	"testing"
)

// Linux (and any other OS besides Windows and macOS) stays unsupported.
func TestUnsupportedPlatformReportsReason(t *testing.T) {
	in, err := Detect(context.Background(), Options{})
	if err != nil || in.Found || in.ReasonCode != ReasonUnsupportedPlatform || in.Reason == "" {
		t.Errorf("%+v %v", in, err)
	}
}
