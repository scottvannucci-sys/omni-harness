package secrets

import "testing"

func TestReadMissingCredentialGuidance(t *testing.T) {
	_, err := Read("omni:test-does-not-exist-4711")
	if err == nil {
		t.Fatal("missing credential must error")
	}
	// the error must carry the cmdkey creation command (actionable guidance)
	if !contains(err.Error(), "cmdkey /generic:omni:test-does-not-exist-4711") {
		t.Fatalf("error missing cmdkey guidance: %v", err)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
