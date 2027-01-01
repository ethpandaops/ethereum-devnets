package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
)

// r2Endpoint is the R2 endpoint of the account that holds the three buckets,
// as in each network's infra/main.tf backend and the deploy workflow.
const r2Endpoint = "https://539bc53131934672bf85e7260ec0b218.r2.cloudflarestorage.com"

// credentialChecks test each credential against what OpenTofu uses it for,
// grouped by the 1Password item it comes from.
var credentialChecks = []struct {
	what  string
	envs  []string
	check func(ctx context.Context) error
}{
	{"state passphrase", []string{"TF_VAR_state_passphrase"}, func(context.Context) error {
		// OpenTofu's pbkdf2 key provider refuses anything shorter.
		if len(os.Getenv("TF_VAR_state_passphrase")) < 16 {
			return errors.New("shorter than 16 characters, so not the one in 1Password")
		}
		return nil
	}},
	{"R2 state-admin", []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, func(ctx context.Context) error {
		return probeBucket(ctx, "ethereum-devnets-state", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY")
	}},
	{"R2 networks-nodes", []string{"TF_VAR_nodes_r2_access_key_id", "TF_VAR_nodes_r2_secret_access_key"}, func(ctx context.Context) error {
		return probeBucket(ctx, "ethereum-devnets-networks", "TF_VAR_nodes_r2_access_key_id", "TF_VAR_nodes_r2_secret_access_key")
	}},
	{"R2 networks-admin", []string{"NETWORKS_R2_ACCESS_KEY_ID", "NETWORKS_R2_SECRET_ACCESS_KEY"}, func(ctx context.Context) error {
		return probeBucket(ctx, "ethereum-devnets-networks", "NETWORKS_R2_ACCESS_KEY_ID", "NETWORKS_R2_SECRET_ACCESS_KEY")
	}},
	// The SSH key list is what the infra module reads first, so a token
	// missing that scope fails here rather than in the plan.
	{"DigitalOcean", []string{"DIGITALOCEAN_TOKEN"}, func(ctx context.Context) error {
		return probeHTTP(ctx, "https://api.digitalocean.com/v2/account/keys?per_page=1", "DIGITALOCEAN_TOKEN")
	}},
	{"Hetzner", []string{"HCLOUD_TOKEN"}, func(ctx context.Context) error {
		return probeHTTP(ctx, "https://api.hetzner.cloud/v1/servers?per_page=1", "HCLOUD_TOKEN")
	}},
	// User tokens and account tokens verify at different URLs.
	{"Cloudflare", []string{"CLOUDFLARE_API_TOKEN"}, func(ctx context.Context) error {
		err := probeHTTP(ctx, "https://api.cloudflare.com/client/v4/user/tokens/verify", "CLOUDFLARE_API_TOKEN")
		if err == nil {
			return nil
		}
		account := strings.TrimSuffix(strings.TrimPrefix(r2Endpoint, "https://"), ".r2.cloudflarestorage.com")
		return probeHTTP(ctx, "https://api.cloudflare.com/client/v4/accounts/"+account+"/tokens/verify", "CLOUDFLARE_API_TOKEN")
	}},
}

// runInit prepares an admin's machine: the tools, the age key, and every
// credential devnetctl infra uses, each checked against its service. It asks
// only for what is missing or fails its check, so it is safe to rerun.
func runInit(envFile string) error {
	ready := true
	fmt.Println("== Tools")
	for _, t := range []struct{ name, install string }{
		{"git", "brew install git"},
		{"sops", "brew install sops (3.12.1 or later)"},
		{"tofu", "brew install opentofu"},
		{"docker", "install Docker Desktop or OrbStack; only genesis needs it"},
		{"gitleaks", "brew install gitleaks; the pre-commit hook runs it"},
	} {
		if _, err := exec.LookPath(t.name); err != nil {
			fmt.Printf("  missing  %s: %s\n", t.name, t.install)
			ready = false
		} else {
			fmt.Printf("  ok       %s\n", t.name)
		}
	}

	// The hook runs gitleaks on every commit, so a secret pasted into a
	// tracked file stops here instead of in CI, after the push.
	fmt.Println("\n== Pre-commit hook")
	if out, _ := exec.Command("git", "config", "--get", "core.hooksPath").Output(); strings.TrimSpace(string(out)) == ".githooks" {
		fmt.Println("  ok       gitleaks runs on every commit")
	} else if err := exec.Command("git", "config", "core.hooksPath", ".githooks").Run(); err != nil {
		fmt.Printf("  FAILED   git config core.hooksPath .githooks: %v\n", err)
		ready = false
	} else {
		fmt.Println("  set      core.hooksPath to .githooks, so gitleaks runs on every commit")
	}

	fmt.Println("\n== Age key")
	if !checkAgeKey() {
		ready = false
	}

	fmt.Printf("\n== Credentials (%s)\n", envFile)
	fromShell := map[string]bool{}
	for _, c := range credentials {
		fromShell[c.Env] = os.Getenv(c.Env) != ""
	}
	var p *prompter
	for {
		if err := loadCredentials(envFile); err != nil {
			return err
		}
		var replace []string
		failed := false
		for _, c := range credentialChecks {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.check(ctx)
			cancel()
			if err == nil {
				fmt.Printf("  ok       %s\n", c.what)
				continue
			}
			failed = true
			fmt.Printf("  FAILED   %s: %v\n", c.what, err)
			for _, e := range c.envs {
				if fromShell[e] {
					fmt.Printf("           %s comes from your shell environment; fix it there\n", e)
				} else {
					replace = append(replace, e)
				}
			}
		}
		if !failed {
			break
		}
		if len(replace) == 0 {
			ready = false
			break
		}
		if p == nil {
			var err error
			if p, err = newPrompter(); err != nil {
				return err
			}
		}
		yes, err := p.confirm("Enter new values for " + strings.Join(replace, ", ") + "?")
		if err != nil {
			return err
		}
		if !yes {
			ready = false
			break
		}
		if err := dropFromEnvFile(envFile, replace); err != nil {
			return err
		}
		for _, e := range replace {
			os.Unsetenv(e)
		}
	}

	if !ready {
		return errors.New("\nnot ready: fix the items above and rerun devnetctl init")
	}
	fmt.Println("\nReady. Next: devnetctl new to create a network, or devnetctl up -network <name> to update one.")
	return nil
}

// checkAgeKey reports which networks' secrets the admin's age key opens.
func checkAgeKey() bool {
	keyFile := os.Getenv("SOPS_AGE_KEY_FILE")
	if keyFile == "" {
		fmt.Println("  missing  SOPS_AGE_KEY_FILE is not set; see docs/admins.md, step 4: Get access to the secrets")
		return false
	}
	if !exists(keyFile) {
		fmt.Printf("  missing  %s doesn't exist; see docs/admins.md, step 4: Get access to the secrets\n", keyFile)
		return false
	}
	fmt.Printf("  ok       %s\n", keyFile)
	paths, _ := filepath.Glob(filepath.Join("networks", "*", "*", "network.yaml"))
	ok := true
	for _, p := range paths {
		dir := filepath.Dir(p)
		if _, err := secrets.LoadNetwork(dir); err != nil {
			fmt.Printf("  FAILED   can't open %s's secrets; until an admin adds your key to .sops.yaml and runs sops updatekeys\n", dir)
			ok = false
		} else {
			fmt.Printf("  ok       opens %s\n", dir)
		}
	}
	return ok
}

// probeBucket reads a key that doesn't exist: R2 answers 404 to a token that
// may read the bucket and 401 or 403 to any other.
func probeBucket(ctx context.Context, bucket, idEnv, secretEnv string) error {
	c := &s3.Client{Endpoint: r2Endpoint, Bucket: bucket, Region: "auto",
		AccessKey: os.Getenv(idEnv), SecretKey: os.Getenv(secretEnv)}
	_, err := c.Get(ctx, "devnetctl-init-probe", 1)
	if err == nil || errors.Is(err, s3.ErrNotFound) {
		return nil
	}
	return fmt.Errorf("can't read bucket %s", bucket)
}

// probeHTTP GETs url with the token in env as a bearer token. It reports only
// the status, never the response body.
func probeHTTP(ctx context.Context, url, env string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv(env))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach %s", req.URL.Host)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	// Cloudflare answers 200 for some failures and says so in the body.
	if strings.HasSuffix(req.URL.Host, "cloudflare.com") {
		var body struct {
			Success bool `json:"success"`
			Result  struct {
				Status string `json:"status"`
			} `json:"result"`
		}
		if json.NewDecoder(resp.Body).Decode(&body) != nil || !body.Success || body.Result.Status != "active" {
			return errors.New("token is not active")
		}
	}
	return nil
}

// dropFromEnvFile removes keys, and the comment line saveEnvFile writes above
// each, from the env file, keeping it readable by the owner only.
func dropFromEnvFile(path string, keys []string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	var out []string
	for _, line := range lines {
		k, _, _ := strings.Cut(strings.TrimSpace(line), "=")
		if slices.Contains(keys, strings.TrimSpace(k)) {
			if n := len(out); n > 0 && strings.HasPrefix(strings.TrimSpace(out[n-1]), "#") {
				out = out[:n-1]
			}
			continue
		}
		out = append(out, line)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(out, "\n")), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
