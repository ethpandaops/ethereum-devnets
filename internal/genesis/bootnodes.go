package genesis

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BootnodePort is bootnodoor_p2p_port in ansible/group_vars/bootnode.yaml.
const BootnodePort = 9010

// Bootnode is one bootnode's public discovery records. ENR carries both
// layers' fork fields; ELENR and CLENR carry one each, for clients that
// reject the other layer's field.
type Bootnode struct {
	Name  string `yaml:"name"`
	IP    string `yaml:"ip"`
	ENR   string `yaml:"enr"`
	ELENR string `yaml:"el_enr"`
	CLENR string `yaml:"cl_enr"`
	Enode string `yaml:"enode"`
}

// BootnodeKey derives a bootnode's secp256k1 key from the network's seed.
// Unlike the template, which gives every bootnode the same key, each
// bootnode gets its own, so each has its own ENR.
func BootnodeKey(seed string, chainID uint64, name string) string {
	h := sha256.Sum256([]byte(seed + ":" + strconv.FormatUint(chainID, 10) + ":" + name))
	return hex.EncodeToString(h[:])
}

// ComputeBootnode runs bootnodoor in devnet shim mode against the network
// config in configDir, which signs the bootnode's ENR with key and prints it,
// then stops the container. The key reaches the container as a mounted file,
// never on a command line.
func ComputeBootnode(image, configDir, name, ip, key string) (Bootnode, error) {
	keyDir, err := os.MkdirTemp("", "devnetctl-bootnode-")
	if err != nil {
		return Bootnode{}, err
	}
	defer os.RemoveAll(keyDir)
	if err := os.WriteFile(filepath.Join(keyDir, "key"), []byte(key), 0o600); err != nil {
		return Bootnode{}, err
	}
	abs, err := filepath.Abs(configDir)
	if err != nil {
		return Bootnode{}, err
	}

	var suffix [4]byte
	rand.Read(suffix[:])
	container := "devnetctl-enr-" + hex.EncodeToString(suffix[:])
	defer exec.Command("docker", "rm", "-f", container).Run()

	cmd := exec.Command("docker", "run", "--rm", "--pull=always", "--name", container,
		"-u", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", abs+":/network-config:ro", "-v", keyDir+":/secrets:ro", image,
		"--private-key=/secrets/key",
		fmt.Sprintf("--devnet-shim=%s:%d", ip, BootnodePort),
		"--el-config=/network-config/genesis.json",
		"--el-genesis-hash=/network-config/deposit_contract_block_hash.txt",
		"--cl-config=/network-config/config.yaml",
		"--genesis-validators-root=/network-config/genesis_validators_root.txt")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Bootnode{}, err
	}
	if err := cmd.Start(); err != nil {
		return Bootnode{}, err
	}

	// The shim prints its records between these markers and then serves them
	// over HTTP until stopped. PRIVKEY is among the lines and is skipped.
	fields := map[string]string{}
	done := make(chan bool, 1)
	go func() {
		s := bufio.NewScanner(stdout)
		for s.Scan() {
			line := s.Text()
			if line == "=== END ===" {
				done <- true
				return
			}
			if k, v, ok := strings.Cut(line, "="); ok && k != "PRIVKEY" {
				fields[k] = v
			}
		}
		done <- false
	}()
	var finished bool
	select {
	case finished = <-done:
	case <-time.After(2 * time.Minute):
	}
	exec.Command("docker", "rm", "-f", container).Run()
	cmd.Wait()

	b := Bootnode{Name: name, IP: ip, ENR: fields["ENR"], ELENR: fields["EL_ENR"], CLENR: fields["CL_ENR"], Enode: fields["ENODE"]}
	if !finished || b.ENR == "" || b.ELENR == "" || b.CLENR == "" || b.Enode == "" {
		return Bootnode{}, fmt.Errorf("%s: bootnodoor printed no records:\n%s", name, redactKeyLines(stderr.String()))
	}
	return b, nil
}

// redactKeyLines drops log lines mentioning the private key; bootnodoor
// logs part of it.
func redactKeyLines(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.Contains(strings.ToLower(l), "private key") && !strings.Contains(l, "PRIVKEY") {
			out = append(out, l)
		}
	}
	return lastLines(strings.Join(out, "\n"), 30)
}
