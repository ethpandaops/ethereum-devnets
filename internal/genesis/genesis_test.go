package genesis

import (
	"os/exec"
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
	// altair bellatrix capella deneb electra fulu gloas heze pq
	want := []string{"0", "0", "0", "0", "5", "5", "10", farFuture, farFuture}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := ForkEpochs(map[string]int{"electra": 5, "fulu": 2}); err == nil {
		t.Error("fulu before electra: want an error")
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
	n := &spec.Network{Genesis: spec.Genesis{Validators: 64}}
	env, err := Env(n, Derive("pilot-devnet-0"), "test test test test test test test test test test test junk", 1, map[string]string{addr: "1000000ETH"})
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
// out as the JSON it parses, and a network without gas_limit must leave the
// generator's defaults alone.
func TestGasLimit(t *testing.T) {
	const mnemonic = "test test test test test test test test test test test junk"
	sourced := func(g int64) string {
		n := &spec.Network{Genesis: spec.Genesis{Validators: 64, GasLimit: g}}
		env, err := Env(n, Derive("pilot-devnet-1"), mnemonic, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", `. /dev/stdin; printf '%s|%s' "${GENESIS_GASLIMIT-unset}" "${GAS_LIMIT_SCHEDULE-unset}"`)
		cmd.Stdin = strings.NewReader(env)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got, want := sourced(150000000), `150000000|[{"epoch": 0, "gas_limit": 150000000}]`; got != want {
		t.Errorf("sourced = %s, want %s", got, want)
	}
	if got := sourced(0); got != "unset|unset" {
		t.Errorf("without gas_limit, sourced = %s, want both unset", got)
	}
}
