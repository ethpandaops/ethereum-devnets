package genesis

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Forks left out before the last scheduled fork activate with the fork
// before them; forks after it stay far in the future.
func TestForkEpochs(t *testing.T) {
	got, err := ForkEpochs(map[string]int{"deneb": 0, "electra": 5, "gloas": 10})
	if err != nil {
		t.Fatal(err)
	}
	// altair bellatrix capella deneb electra fulu gloas heze pq izar
	want := []string{"0", "0", "0", "0", "5", "5", "10", farFuture, farFuture, farFuture}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// Izar implies every fork before it but pq, which it replaced.
	want = []string{"0", "0", "0", "0", "0", "0", "0", "0", farFuture, "3"}
	if got, err = ForkEpochs(map[string]int{"heze": 0, "izar": 3}); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
	if _, err := ForkEpochs(map[string]int{"electra": 5, "fulu": 2}); err == nil {
		t.Error("fulu before electra: want an error")
	}
}

func TestChainIDOverride(t *testing.T) {
	n := &spec.Network{Name: "orb-devnet-0"}
	derived := Derive(n)
	n.Genesis.ChainID = 708091751
	got := Derive(n)
	if got.ChainID != 708091751 {
		t.Errorf("chain ID = %d, want 708091751", got.ChainID)
	}
	if got.ForkSuffix != derived.ForkSuffix {
		t.Errorf("fork suffix changed with the chain ID: %s, want %s", got.ForkSuffix, derived.ForkSuffix)
	}
	env, err := Env(&spec.Network{Name: "orb-devnet-0", Genesis: spec.Genesis{Validators: 64, ChainID: 708091751}}, got, "test test test test test test test test test test test junk", 1, nil)
	if err != nil || !strings.Contains(env, `export CHAIN_ID="708091751"`) {
		t.Errorf("CHAIN_ID not 708091751: %v\n%s", err, env)
	}
}

// Private key 1's address is a well-known vector. Env premines it next to
// template-devnets' fixed accounts.
func TestPremine(t *testing.T) {
	addr, err := Address("0x0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil || addr != "0x7e5f4552091a69125d5dfcb7b8c2659029395bdf" {
		t.Fatalf("Address = %s, %v", addr, err)
	}
	if _, err := Address("0x1234"); err == nil {
		t.Error("a short key: want an error")
	}
	n := &spec.Network{Name: "pilot-devnet-0", Genesis: spec.Genesis{Validators: 64}}
	env, err := Env(n, Derive(n), "test test test test test test test test test test test junk", 1, map[string]string{addr: "1000000ETH"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"0x7e5f4552091a69125d5dfcb7b8c2659029395bdf":{"balance":"1000000ETH"}`, `"0x9a97ee9d32a0d68406e32b34c92afb81ce2bc467":{"balance":"100000ETH"}`} {
		if !strings.Contains(env, want) {
			t.Errorf("EL_PREMINE_ADDRS lacks %s:\n%s", want, env)
		}
	}
}

// The generator sources the env file in a shell, so the schedule must come
// out as the JSON it parses. The genesis gas limit and the schedule are set
// apart: a network with Gloas always has a schedule, whatever its gas_limit.
func TestGasLimit(t *testing.T) {
	const mnemonic = "test test test test test test test test test test test junk"
	for _, tc := range []struct {
		name     string
		limit    int64
		schedule []spec.GasLimitEntry
		forks    map[string]int
		want     string
	}{
		{"default at genesis", 0, nil, map[string]int{"gloas": 0}, `200000000|[{"epoch":0,"gas_limit":200000000}]`},
		{"default at a later Gloas", 0, nil, map[string]int{"fulu": 0, "gloas": 5}, `unset|[{"epoch":5,"gas_limit":200000000}]`},
		{"Gloas implied by a later fork", 0, nil, map[string]int{"fulu": 0, "pq": 0}, `200000000|[{"epoch":0,"gas_limit":200000000}]`},
		{"genesis limit alone", 60000000, nil, map[string]int{"gloas": 0}, `60000000|[{"epoch":0,"gas_limit":200000000}]`},
		{"schedule alone", 0, []spec.GasLimitEntry{{Epoch: 1, GasLimit: 100000000}, {Epoch: 9, GasLimit: 150000000}}, map[string]int{"gloas": 1}, `unset|[{"epoch":1,"gas_limit":100000000},{"epoch":9,"gas_limit":150000000}]`},
		{"no Gloas", 60000000, nil, map[string]int{"fulu": 0}, "60000000|unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &spec.Network{Name: "pilot-devnet-1", Genesis: spec.Genesis{Validators: 64, GasLimit: tc.limit, GasLimitSchedule: tc.schedule, Forks: tc.forks}}
			env, err := Env(n, Derive(n), mnemonic, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", `. /dev/stdin; printf '%s|%s' "${GENESIS_GASLIMIT-unset}" "${GAS_LIMIT_SCHEDULE-unset}"`)
			cmd.Stdin = strings.NewReader(env)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("sourced = %s, want %s", out, tc.want)
			}
		})
	}
	for name, forks := range map[string]map[string]int{"before Gloas": {"fulu": 0, "gloas": 5}, "without Gloas": {"fulu": 0}} {
		n := &spec.Network{Name: "pilot-devnet-1", Genesis: spec.Genesis{Validators: 64, GasLimitSchedule: []spec.GasLimitEntry{{Epoch: 0, GasLimit: 1}}, Forks: forks}}
		if _, err := Env(n, Derive(n), mnemonic, 1, nil); err == nil {
			t.Errorf("a schedule %s was accepted", name)
		}
	}
}

// A generator that can't find a hash in the genesis state writes "null",
// as the pq-orb generator did for a state without eth1_data; genesis must
// stop there instead of keeping the files.
func TestCheckHashes(t *testing.T) {
	const root = "0x4bb96fad7011852229832545e0281d72a3ae728467b52413ae7a23ef53359e5e"
	const hash = "0x6a6c6a1a1fa46ace01b9f703ec1ba5692c2c13ab58fc68cbacb2c7ef84257427"
	for _, tc := range []struct{ name, blockHash, wantErr string }{
		{"hashes", hash, ""},
		{"trailing newline", hash + "\n", ""},
		{"null", "null", `wrote "null" to deposit_contract_block_hash.txt`},
		{"short", hash[:65], "not a 32-byte hash"},
		{"missing", "", "wrote no deposit_contract_block_hash.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "genesis_validators_root.txt"), []byte(root), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.blockHash != "" {
				if err := os.WriteFile(filepath.Join(dir, "deposit_contract_block_hash.txt"), []byte(tc.blockHash), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := checkHashes(dir)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}
