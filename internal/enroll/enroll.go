// Package enroll encodes the connection key a user pastes into a connector,
// and holds the TLS helpers both sides use to pin the manager's certificate.
package enroll

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

const keyPrefix = "hfk1_"

// Key is what a connector needs to find and trust the manager the first time.
type Key struct {
	Address     string `json:"a"` // host:port of the manager's control port
	Fingerprint string `json:"f"` // sha256 of the manager certificate, hex
	InstanceID  string `json:"i"`
	Code        string `json:"c"` // one-time enrollment code
}

// Encode returns the text form, e.g. "hfk1_eyJhIjoi...".
func (k Key) Encode() string {
	raw, _ := json.Marshal(k)
	return keyPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

// Decode parses a connection key. Whitespace around it is ignored.
func Decode(s string) (Key, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, keyPrefix) {
		return Key{}, errors.New("not a HassFleet connection key (it should start with hfk1_)")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, keyPrefix))
	if err != nil {
		return Key{}, errors.New("connection key is damaged; copy it again")
	}
	var k Key
	if err := json.Unmarshal(raw, &k); err != nil || k.Address == "" || k.Fingerprint == "" || k.InstanceID == "" || k.Code == "" {
		return Key{}, errors.New("connection key is incomplete; copy it again")
	}
	return k, nil
}

// Fingerprint returns the hex sha256 of a DER certificate.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// PinnedTLS returns a client config that only accepts a certificate with the
// given fingerprint. The manager uses a self-signed certificate, so pinning
// replaces normal CA validation.
func PinnedTLS(fingerprint string) *tls.Config {
	want := strings.ToLower(strings.ReplaceAll(fingerprint, ":", ""))
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // replaced by the pin check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("manager sent no certificate")
			}
			if Fingerprint(raw[0]) != want {
				return errors.New("manager certificate does not match the connection key")
			}
			return nil
		},
	}
}
