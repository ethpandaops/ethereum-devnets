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
func Load(path string) (map[string]string, error) {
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
	out := map[string]string{}
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out, nil
}

// Require returns the named values, or an error naming every missing one.
func Require(all map[string]string, path string, names ...string) ([]string, error) {
	var vals, missing []string
	for _, n := range names {
		if all[n] == "" {
			missing = append(missing, n)
		}
		vals = append(vals, all[n])
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s: missing %s", path, strings.Join(missing, ", "))
	}
	return vals, nil
}
