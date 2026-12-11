package netpolicy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const certValidity = 397 * 24 * time.Hour

// Certificate is a loaded TLS identity and its SHA-256 fingerprint.
type Certificate struct {
	TLS         tls.Certificate
	Fingerprint string
	NotAfter    time.Time
}

// EnsureSelfSigned loads or creates a private self-signed certificate in dir
// covering hosts (IP addresses or DNS names). It is regenerated when the host
// set changes or it is within 30 days of expiry.
func EnsureSelfSigned(dir string, hosts []string, now time.Time) (Certificate, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Certificate{}, err
	}
	certPath, keyPath := filepath.Join(dir, "network-cert.pem"), filepath.Join(dir, "network-key.pem")
	wanted := normalizeHosts(hosts)
	if cert, err := LoadPair(certPath, keyPath); err == nil {
		leaf := cert.TLS.Leaf
		if leaf != nil && now.Add(30*24*time.Hour).Before(leaf.NotAfter) && slices.Equal(certHosts(leaf), wanted) {
			return cert, nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Footbridge private network"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, host := range wanted {
		if ip := net.ParseIP(host); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, host)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return Certificate{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return Certificate{}, err
	}
	if err := writePrivate(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})); err != nil {
		return Certificate{}, err
	}
	if err := writePrivate(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		return Certificate{}, err
	}
	return LoadPair(certPath, keyPath)
}

// LoadPair loads a PEM certificate chain and key.
func LoadPair(certPath, keyPath string) (Certificate, error) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return Certificate{}, err
	}
	if len(pair.Certificate) == 0 {
		return Certificate{}, errors.New("certificate file is empty")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return Certificate{}, err
	}
	pair.Leaf = leaf
	sum := sha256.Sum256(leaf.Raw)
	return Certificate{TLS: pair, Fingerprint: formatFingerprint(sum[:]), NotAfter: leaf.NotAfter}, nil
}

// TLSConfig returns a modern server configuration for cert.
func TLSConfig(cert Certificate) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert.TLS}}
}

func formatFingerprint(sum []byte) string {
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}

func normalizeHosts(hosts []string) []string {
	out := []string{}
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if ip := net.ParseIP(host); ip != nil {
			host = ip.String()
		}
		if host != "" && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	slices.Sort(out)
	return out
}

func certHosts(cert *x509.Certificate) []string {
	hosts := append([]string(nil), cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		hosts = append(hosts, ip.String())
	}
	return normalizeHosts(hosts)
}

func writePrivate(path string, data []byte) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		os.Remove(temp)
		return fmt.Errorf("store %s: %w", filepath.Base(path), err)
	}
	return nil
}
