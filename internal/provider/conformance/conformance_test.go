package conformance

// The gate: every adapter must pass the suite (run on every go test).

import "testing"

func TestProviderConformance(t *testing.T) {
	RunSynthetic(t)
}
