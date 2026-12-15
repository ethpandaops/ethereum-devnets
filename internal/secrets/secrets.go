// Package secrets reads a network's secrets.sops.yaml through the sops CLI.
// Values stay in memory; nothing here writes or prints them.
package secrets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// Load decrypts path with sops, which finds the caller's age identity
// (SOPS_AGE_KEY_FILE locally, SOPS_AGE_KEY in CI).
func Load(path string) (map[string]any, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("sops", "decrypt", "--output-type", "json", path)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("sops decrypt %s: %v\n%s", path, err, strings.TrimSpace(stderr.String()))
	}
	var raw map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		return nil, fmt.Errorf("%s: not a map of secrets", path)
	}
	delete(raw, "sops")
	return raw, nil
}

// Require returns the named string values, or an error naming every one
// that is missing or not a string.
func Require(all map[string]any, path string, names ...string) ([]string, error) {
	var vals, missing []string
	for _, n := range names {
		v, _ := all[n].(string)
		if v == "" {
			missing = append(missing, n)
		}
		vals = append(vals, v)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s: missing %s", path, strings.Join(missing, ", "))
	}
	return vals, nil
}

// Values lists every string inside v, such as a secret's fields, so callers
// can check that none of them leaks into a file.
func Values(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, Values(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for _, e := range x {
			out = append(out, Values(e)...)
		}
		return out
	}
	return nil
}
