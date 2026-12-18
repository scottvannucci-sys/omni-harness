package secrets

import (
	"runtime"
	"testing"
)

func TestReadMissingCredentialGuidance(t *testing.T) {
	const name = "omni:test-does-not-exist-4711"
	const envName = "OMNI_SECRET_OMNI_TEST_DOES_NOT_EXIST_4711"

	if runtime.GOOS != "windows" {
		t.Setenv(envName, "")
	}

	_, err := Read(name)

	if err == nil {
		t.Fatal("missing credential must error")
	}

	expected := envName

	if runtime.GOOS == "windows" {
		expected = "cmdkey /generic:" + name
	}

	if !contains(err.Error(), expected) {
		t.Fatalf("error missing platform-specific guidance %q: %v", expected, err)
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
