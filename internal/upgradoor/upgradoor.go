// Package upgradoor issues each node's upgradoor identity in CI, so nodes
// never hold the network's upgradoor seed: with the seed, anyone can sign
// certificates for every host of the network.
package upgradoor

import (
	"crypto/hkdf"
	"crypto/mldsa"
	"crypto/sha256"
	"fmt"

	"github.com/ethpandaops/upgradoor/pkg/identity"
)

// hostKeySalt separates host keys from every key upgradoor itself derives
// from the seed.
const hostKeySalt = "ethereum-devnets/upgradoor-host-v1"

// SignerPublicKey is upgradoor_signer_public_key, which every agent pins.
func SignerPublicKey(seed []byte) (string, error) {
	key, err := identity.DeriveSignerKey(seed)
	if err != nil {
		return "", err
	}
	return identity.EncodePublicKey(key.PublicKey()), nil
}

// Host returns a node's host key file content and its certificate. The key is
// derived from the seed, so every deploy issues the same identity and a
// redeploy never changes a host's key.
func Host(seed []byte, network, hostname string) (key, cert string, err error) {
	if len(seed) < identity.MinSeedLength {
		return "", "", identity.ErrSeedTooShort
	}
	raw, err := hkdf.Key(sha256.New, seed, []byte(hostKeySalt), network+"/"+hostname, mldsa.PrivateKeySize)
	if err != nil {
		return "", "", err
	}
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), raw)
	if err != nil {
		return "", "", fmt.Errorf("upgradoor host key: %w", err)
	}
	cert, err = identity.IssueCertificate(seed, priv.PublicKey(), identity.CertificateSpec{Network: network, Hostname: hostname})
	if err != nil {
		return "", "", err
	}
	return identity.EncodePrivateKey(priv), cert, nil
}
