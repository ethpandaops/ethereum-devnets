package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A committed secrets file must be fully encrypted to exactly the recipients
// its creation rule lists; anything else would publish plaintext or lock
// someone out.
func TestCheckEncrypted(t *testing.T) {
	const rules = `creation_rules:
  - path_regex: (^|/)ingress\.sops\.yaml$
    key_groups:
      - age: [age1pqadmin, age1platform]
  - path_regex: (^|/)secrets\.sops\.yaml$
    key_groups:
      - age: [age1pqadmin, age1pqci]
`
	meta := func(recipients ...string) string {
		s := "sops:\n    age:\n"
		for _, r := range recipients {
			s += "        - recipient: " + r + "\n          enc: x\n"
		}
		return s + "    version: 3.13.3\n"
	}
	const enc = `ENC[AES256_GCM,data:abc,type:str]`
	for _, tc := range []struct {
		name, file, body, wantErr string
	}{
		{"encrypted to its rule", "secrets.sops.yaml",
			"a: " + enc + "\nb:\n    c: " + enc + "\n    d:\n        - " + enc + "\n" + meta("age1pqci", "age1pqadmin"), ""},
		{"shared file has its own rule", "ingress.sops.yaml",
			"secret_loki: " + enc + "\n" + meta("age1pqadmin", "age1platform"), ""},
		{"decrypted in place", "secrets.sops.yaml", "a: hunter2hunter2\n", "not SOPS-encrypted"},
		{"one nested value in plaintext", "secrets.sops.yaml",
			"a: " + enc + "\nb:\n    c: plain\n" + meta("age1pqadmin", "age1pqci"), "b.c is not encrypted"},
		{"unencrypted suffix", "secrets.sops.yaml",
			"b:\n    c_unencrypted: " + enc + "\n" + meta("age1pqadmin", "age1pqci"), "b.c_unencrypted is not encrypted"},
		{"partial encryption", "secrets.sops.yaml",
			"a: " + enc + "\n" + meta("age1pqadmin", "age1pqci") + "    encrypted_regex: ^pass\n", "leaves values in plaintext"},
		{"recipient removed but not updated", "secrets.sops.yaml",
			"a: " + enc + "\n" + meta("age1pqadmin", "age1pqci", "age1pqformer"), "sops updatekeys"},
		{"recipient added but not updated", "secrets.sops.yaml",
			"a: " + enc + "\n" + meta("age1pqadmin"), "sops updatekeys"},
		{"another file's rule", "ingress.sops.yaml",
			"secret_loki: " + enc + "\n" + meta("age1pqadmin", "age1pqci"), "sops updatekeys"},
		{"no rule", "other.sops.yaml", "a: " + enc + "\n" + meta("age1pqadmin"), "no creation rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "networks", "pilot", "devnet-0")
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(root, ".sops.yaml"), []byte(rules), 0o644)
			os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.body), 0o644)
			err := CheckEncrypted(root, dir)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("err = %v, want none", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
