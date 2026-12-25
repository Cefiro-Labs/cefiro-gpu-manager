package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// certificate loads tls.crt and tls.key from the data directory, or creates a
// self-signed pair when there is neither. Put your own files there to use a real
// certificate.
func certificate(dir string) (tls.Certificate, error) {
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	// Lstat: a link to a file that cannot be reached is also somebody's.
	_, noCrt := os.Lstat(crt)
	_, noKey := os.Lstat(key)
	switch {
	case !os.IsNotExist(noCrt) && !os.IsNotExist(noKey):
		return tls.LoadX509KeyPair(crt, key)
	case !os.IsNotExist(noCrt):
		return tls.Certificate{}, half(crt, key)
	case !os.IsNotExist(noKey):
		return tls.Certificate{}, half(key, crt)
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	dnsNames := []string{"cefiro-gpu-manager", "localhost"}
	if h, err := os.Hostname(); err == nil && h != "" && !slices.Contains(dnsNames, h) {
		dnsNames = append(dnsNames, h)
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			if !slices.ContainsFunc(ips, ip.Equal) {
				ips = append(ips, ip)
			}
		}
	}
	t := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "cefiro-gpu-manager"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: dnsNames, IPAddresses: ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := writePrivate(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		return tls.Certificate{}, err
	}
	if err := writePrivate(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})); err != nil {
		_ = os.Remove(crt)
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(crt, key)
}

func half(there, missing string) error {
	return fmt.Errorf("HTTPS: %[1]s is there but %[2]s is missing. Put it there under that name, or delete %[1]s to have both created. / "+
		"está %[1]s pero falta %[2]s. Ponlo ahí con ese nombre, o borra %[1]s para que se creen los dos", there, missing)
}
