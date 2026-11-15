//go:build !windows

// Package secrets: non-Windows stub — credential refs resolve to an
// environment-variable lookup instead (OMNI_SECRET_<NAME>, uppercased),
// keeping the config schema identical across platforms.
package secrets

import (
	"fmt"
	"os"
	"strings"
)

// Read resolves a secret reference: on non-Windows platforms the name maps
// to the environment variable OMNI_SECRET_<NAME> (uppercased, non-word
// chars to underscore).
func Read(name string) (string, error) {
	key := "OMNI_SECRET_" + strings.ToUpper(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, name))
	if v := os.Getenv(key); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("secret %q not found — set the %s environment variable", name, key)
}
