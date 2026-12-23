// Package tlspin makes a self-signed certificate and lets agents trust exactly
// that one, so a private installation is encrypted without a public domain.
package tlspin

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
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

func fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

// Ensure creates the certificate once and returns its fingerprint.
func Ensure(certFile, keyFile string) (string, error) {
	if b, err := os.ReadFile(certFile); err == nil {
		p, _ := pem.Decode(b)
		if p == nil {
			return "", errors.New(certFile + " is not a certificate")
		}
		return fingerprint(p.Bytes), nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return "", err
	}
	host, _ := os.Hostname()
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Trunkline " + host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, BasicConstraintsValid: true}
	if host != "" {
		t.DNSNames = append(t.DNSNames, host)
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			t.IPAddresses = append(t.IPAddresses, n.IP)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return "", err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return "", err
	}
	return fingerprint(der), os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

// Transport returns a transport that accepts only the pinned certificate, or
// one with the normal checks when pin is empty.
func Transport(pin string) http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if pin == "" {
		return t
	}
	want := []byte(strings.ToLower(strings.ReplaceAll(pin, ":", "")))
	t.TLSClientConfig = &tls.Config{
		// The chain cannot be checked for a self-signed certificate. The exact
		// certificate is compared below instead, on every connection.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || subtle.ConstantTimeCompare([]byte(fingerprint(cs.PeerCertificates[0].Raw)), want) != 1 {
				return errors.New("the server's certificate does not match the expected fingerprint (-pin); for a server behind a proxy with its own certificate, leave the fingerprint out")
			}
			return nil
		},
	}
	return t
}
