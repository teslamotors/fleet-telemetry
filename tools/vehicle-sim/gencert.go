package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// The fleet-telemetry server derives the client identity from the issuer CN of
// the client certificate (messages/identity.go, knownIssuers). A local test CA
// therefore has to carry one of those names. The server has no dev or
// self-signed mode, which is the main reason a simulator is needed at all.
const devIssuerCN = "TeslaMotors"

func writePem(path, blockType string, der []byte) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600)
}

func writeKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return writePem(path, "EC PRIVATE KEY", der)
}

// GenerateDevCerts writes a CA, a server cert for localhost/127.0.0.1 and a
// vehicle client cert whose CN is the VIN.
func GenerateDevCerts(dir, vin string) (map[string]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: devIssuerCN},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour * 365),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}

	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serverTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour * 365),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTmpl, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}

	vehicleKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	vehicleTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: vin},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour * 365),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	vehicleDER, err := x509.CreateCertificate(rand.Reader, vehicleTmpl, caCert, &vehicleKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}

	paths := map[string]string{
		"ca":       filepath.Join(dir, "ca.pem"),
		"server":   filepath.Join(dir, "server.pem"),
		"serverk":  filepath.Join(dir, "server-key.pem"),
		"vehicle":  filepath.Join(dir, "vehicle.pem"),
		"vehiclek": filepath.Join(dir, "vehicle-key.pem"),
	}
	if err := writePem(paths["ca"], "CERTIFICATE", caDER); err != nil {
		return nil, err
	}
	if err := writePem(paths["server"], "CERTIFICATE", serverDER); err != nil {
		return nil, err
	}
	if err := writeKey(paths["serverk"], serverKey); err != nil {
		return nil, err
	}
	if err := writePem(paths["vehicle"], "CERTIFICATE", vehicleDER); err != nil {
		return nil, err
	}
	if err := writeKey(paths["vehiclek"], vehicleKey); err != nil {
		return nil, err
	}
	fmt.Printf("dev certs written to %s (CA CN=%s, vehicle CN=%s)\n", dir, devIssuerCN, vin)
	return paths, nil
}
