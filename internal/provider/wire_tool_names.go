package provider

import (
	"crypto/sha256"
	"fmt"
	"regexp"
)

var validWireToolName = regexp.MustCompile(
	`^[A-Za-z0-9_-]{1,64}$`,
)

var invalidWireToolChars = regexp.MustCompile(
	`[^A-Za-z0-9_-]`,
)

// Canonical tool identities remain unchanged outside
// the provider boundary.
func wireToolName(name string) string {
	if validWireToolName.MatchString(name) {
		return name
	}

	prefix := invalidWireToolChars.ReplaceAllString(name, "_")

	if prefix == "" {
		prefix = "tool"
	}

	if len(prefix) > 30 {
		prefix = prefix[:30]
	}

	sum := sha256.Sum256([]byte(name))

	return fmt.Sprintf("%s_%x", prefix, sum[:16])
}

// Rewrite only the private wire request.
// History participates in collision detection, but
// only currently advertised tools may be dispatched.
func mapWireToolNames(
	req *chatRequest,
	tools []ToolDef,
) (map[string]string, error) {

	owners := make(map[string]string)
	allowed := make(map[string]string)

	encode := func(name string) (string, error) {
		alias := wireToolName(name)

		if prior, ok := owners[alias]; ok && prior != name {
			return "", fmt.Errorf(
				"tool-name collision: %q and %q",
				prior, name,
			)
		}

		owners[alias] = name

		return alias, nil
	}

	for _, t := range tools {
		if t.Name == "" {
			return nil, fmt.Errorf("empty tool name")
		}

		alias, err := encode(t.Name)

		if err != nil {
			return nil, err
		}

		if _, exists := allowed[alias]; exists {
			return nil, fmt.Errorf(
				"duplicate tool definition: %q",
				t.Name,
			)
		}

		allowed[alias] = t.Name
		t.Name = alias

		req.Tools = append(req.Tools, wireToolDef{
			Type:     "function",
			Function: t,
		})
	}

	for i := range req.Messages {
		for j := range req.Messages[i].ToolCalls {
			f := &req.Messages[i].ToolCalls[j].Function

			alias, err := encode(f.Name)

			if err != nil {
				return nil, err
			}

			f.Name = alias
		}
	}

	return allowed, nil
}
