package upgradoor

import (
	"strings"
	"testing"

	"github.com/ethpandaops/upgradoor/pkg/identity"
)

// The certificate verifies against the signer key agents pin and names the
// public half of the key shipped with it; hosts never share a key.
func TestHost(t *testing.T) {
	seed := []byte(strings.Repeat("s", 40))
	key, cert, err := Host(seed, "pilot-devnet-0", "teku-besu-1")
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := SignerPublicKey(seed)
	spk, _ := identity.DecodePublicKey(signer)
	c, err := identity.VerifyCertificate(spk, "pilot-devnet-0", cert)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := identity.DecodePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := c.HostKey()
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "teku-besu-1" || !pub.Equal(priv.PublicKey()) {
		t.Errorf("certificate for %s does not match the shipped key", c.Subject)
	}
	again, _, _ := Host(seed, "pilot-devnet-0", "teku-besu-1")
	other, _, _ := Host(seed, "pilot-devnet-0", "teku-besu-2")
	if again != key || other == key {
		t.Error("want the same key on every deploy and a different key per host")
	}
}
