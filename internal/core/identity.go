package core

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Identity is this device's long-term key. The ID is the full SHA-256 of the
// public key, so knowing an ID is enough to verify whoever claims it.
type Identity struct {
	ID   string
	cert tls.Certificate
}

func idOf(cert *x509.Certificate) string {
	h := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(h[:]))
}

func LoadIdentity(dir string) (*Identity, error) {
	path := filepath.Join(dir, "identity.key")
	var seed []byte
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		seed = make([]byte, ed25519.SeedSize)
		rand.Read(seed)
		enc, err := protect(seed)
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(path, enc); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if seed, err = unprotect(b); err != nil {
			return nil, errors.New("this device's key can't be unlocked by this user account: " + err.Error())
		}
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("this device's key file is damaged")
	}
	key := ed25519.NewKeyFromSeed(seed)
	// The certificate only carries the public key. Names and dates in it are
	// never trusted, so they are constant and don't leak anything.
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "bunshare"},
		NotBefore:    time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Identity{ID: idOf(leaf), cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}}, nil
}

// serverTLS demands a client key but accepts any: what an unknown key may do
// (only ask to pair) is decided per request in server.go.
func (id *Identity) serverTLS() *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{id.cert},
		ClientAuth:             tls.RequireAnyClientCert,
		NextProtos:             []string{"http/1.1"},
		SessionTicketsDisabled: true,
	}
}

var ErrWrongDevice = errors.New("the device that answered is not the one you paired with, so the connection was refused")

// clientTLS connects only to a device whose ID passes check. When pairing by
// address the ID is not known yet: the first key seen is locked in, and the
// pairing code is what proves it is the right one.
func (id *Identity) clientTLS(check func(peerID string) error) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{id.cert},
		NextProtos:   []string{"http/1.1"},
		// Certificate authorities mean nothing here. Skipping that check is safe
		// only because VerifyConnection compares the key itself; TLS still makes
		// the other side prove it holds the private half.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return ErrWrongDevice
			}
			return check(idOf(cs.PeerCertificates[0]))
		},
	}
}
