// Package apitls makes and pins the certificate of the system daemon's TCP
// listener. No public CA knows these machines, so the daemon signs its own
// certificate once and clients check its fingerprint (or use it as a CA file).
package apitls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KilianSen/used/internal/sysdir"
)

var loadMu sync.Mutex // listeners starting together must not each create a pair

// Load returns the certificate in dir (api.crt, api.key), creating it on first
// use for hosts and this machine's own names. Clients pin it, so it's never
// replaced: not for other hosts, and a broken pair is an error, not a reason
// for a new one. To get a new certificate, delete both files.
func Load(dir string, hosts []string) (cert tls.Certificate, fingerprint string, err error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	crt, key := filepath.Join(dir, "api.crt"), filepath.Join(dir, "api.key")
	if missing(crt) && missing(key) {
		if err := create(crt, key, hosts); err != nil {
			return tls.Certificate{}, "", fmt.Errorf("creating the API certificate: %w", err)
		}
	}
	cert, err = tls.LoadX509KeyPair(crt, key) // also checks that they belong together
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("API certificate %s with key %s: %w (delete both for a new one; clients must then pin it again)", crt, key, err)
	}
	return cert, hash(cert.Certificate[0]), nil
}

// missing is only true if the file surely isn't there: one we can't read
// must not be replaced.
func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func create(crt, key string, hosts []string) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial.Add(serial, big.NewInt(1)), // must be positive
		Subject:      pkix.Name{CommonName: "used API"},
		NotBefore:    now.Add(-24 * time.Hour), // clients' clocks may be behind
		NotAfter:     now.AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// Its own CA, so that `curl --cacert api.crt` accepts it.
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
	}
	tmpl.DNSNames, tmpl.IPAddresses = names(hosts)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}
	pk, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	if err := sysdir.WritePrivate(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk})); err != nil {
		return err
	}
	if err := sysdir.Write(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		os.Remove(key) // or the next start finds half a pair
		return err
	}
	return nil
}

var dnsName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// names splits hosts plus this machine's own names into SANs, leaving out
// what can't be one (wildcard addresses, a hostname with odd characters).
func names(hosts []string) (dns []string, ips []net.IP) {
	hostname, _ := os.Hostname()
	all := append(slices.Clone(hosts), hostname, "localhost", "127.0.0.1", "::1", "host.docker.internal")
	for _, h := range all {
		h, _, _ = strings.Cut(strings.Trim(strings.ToLower(h), "[]"), "%") // IPv6 brackets, zone
		h = strings.TrimSuffix(h, ".")
		if ip := net.ParseIP(h); ip != nil {
			if !ip.IsUnspecified() && !slices.ContainsFunc(ips, ip.Equal) {
				ips = append(ips, ip)
			}
		} else if dnsName.MatchString(h) && !slices.Contains(dns, h) {
			dns = append(dns, h)
		}
	}
	return dns, ips
}

func hash(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// Fingerprint returns the lowercase hex SHA-256 of the certificate in a file.
func Fingerprint(certPath string) (string, error) {
	b, err := os.ReadFile(certPath)
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", fmt.Errorf("%s: no certificate in it", certPath)
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return "", fmt.Errorf("%s: %w", certPath, err)
	}
	return hash(block.Bytes), nil
}

// ClientConfig accepts only the server certificate with this fingerprint
// (hex; upper case and openssl's colons are fine), whatever its names or dates.
func ClientConfig(fingerprint string) *tls.Config {
	want := []byte(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(fingerprint), ":", "")))
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // replaced by the check below
		// Not VerifyPeerCertificate: that one is skipped on resumed sessions.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server sent no certificate")
			}
			got := hash(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare([]byte(got), want) != 1 {
				return fmt.Errorf("the server's certificate has fingerprint %s, not the pinned one", got)
			}
			return nil
		},
	}
}
