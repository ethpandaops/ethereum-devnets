package secrets

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// CheckEncrypted fails unless every *.sops.yaml in dir is fully encrypted
// and encrypted to exactly the recipients .sops.yaml in root gives its path.
// It reads only what SOPS leaves in plaintext, so it needs no key: a file
// someone decrypted in place and committed, or forgot to re-encrypt after a
// recipient change (sops updatekeys), fails here.
func CheckEncrypted(root, dir string) error {
	raw, err := os.ReadFile(filepath.Join(root, ".sops.yaml"))
	if err != nil {
		return err
	}
	var cfg struct {
		Rules []struct {
			PathRegex string `yaml:"path_regex"`
			KeyGroups []struct {
				Age []string `yaml:"age"`
			} `yaml:"key_groups"`
		} `yaml:"creation_rules"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf(".sops.yaml: %w", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.sops.yaml"))
	if err != nil {
		return err
	}
	for _, path := range files {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		var want []string
		matched := false
		for _, r := range cfg.Rules {
			re, err := regexp.Compile(r.PathRegex)
			if err != nil {
				return fmt.Errorf(".sops.yaml: path_regex %q: %w", r.PathRegex, err)
			}
			if re.MatchString(rel) {
				for _, g := range r.KeyGroups {
					want = append(want, g.Age...)
				}
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: no creation rule in .sops.yaml matches it", rel)
		}
		if err := checkFile(path, rel, want); err != nil {
			return err
		}
	}
	return nil
}

func checkFile(path, rel string, want []string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	meta, _ := doc["sops"].(map[string]any)
	if meta == nil {
		return fmt.Errorf("%s: not SOPS-encrypted; encrypt it with sops encrypt -i", rel)
	}
	var got []string
	ages, _ := meta["age"].([]any)
	for _, a := range ages {
		if m, ok := a.(map[string]any); ok {
			r, _ := m["recipient"].(string)
			got = append(got, r)
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s: encrypted to %d recipients, but .sops.yaml lists %d different ones; run sops updatekeys %s", rel, len(got), len(want), rel)
	}
	for _, k := range []string{"encrypted_regex", "unencrypted_regex", "encrypted_suffix", "mac_only_encrypted"} {
		if v, ok := meta[k]; ok && v != false {
			return fmt.Errorf("%s: sops %s leaves values in plaintext; encrypt every value", rel, k)
		}
	}
	for k, v := range doc {
		if k == "sops" {
			continue
		}
		if p := plaintext(v, k); p != "" {
			return fmt.Errorf("%s: %s is not encrypted", rel, p)
		}
	}
	return nil
}

// plaintext names the first value under v, at path, that SOPS didn't encrypt.
func plaintext(v any, path string) string {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if strings.HasSuffix(k, "_unencrypted") {
				return path + "." + k
			}
			if p := plaintext(e, path+"."+k); p != "" {
				return p
			}
		}
	case []any:
		for i, e := range x {
			if p := plaintext(e, fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	case string:
		if !strings.HasPrefix(x, "ENC[") {
			return path
		}
	default:
		return path
	}
	return ""
}
