package hostlog

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"testing"
	"time"
)

// Synthetic identities, in-memory duplex transport only. No sockets or keys on disk.
func TestHostLogMutualTLS(t *testing.T) {
	now := time.Now()
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	leaf := func(i int64, dns string, use x509.ExtKeyUsage) tls.Certificate {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(i), DNSNames: []string{dns}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{use}}
		der, err := x509.CreateCertificate(rand.Reader, template, root, pub, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	}
	agent := leaf(2, "agent.test", x509.ExtKeyUsageServerAuth)
	control := leaf(3, "control.test", x509.ExtKeyUsageClientAuth)
	for _, name := range []string{"ok", "unknown", "missing", "old", "wrong"} {
		t.Run(name, func(t *testing.T) {
			server := &tls.Config{Certificates: []tls.Certificate{agent}, SessionTicketsDisabled: true, MinVersion: tls.VersionTLS13}
			requireController(server, pool)
			client := &tls.Config{Certificates: []tls.Certificate{control}}
			requireAgent(client, pool, "agent.test")
			switch name {
			case "unknown":
				client.RootCAs = x509.NewCertPool()
			case "missing":
				client.Certificates = nil
			case "old":
				client.MaxVersion = tls.VersionTLS12
				client.MinVersion = tls.VersionTLS12
			case "wrong":
				client.ServerName = "wrong.test"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			s, c := tls.Server(a, server), tls.Client(b, client)
			done := make(chan error, 1)
			go func() { done <- s.HandshakeContext(ctx) }()
			clientErr := c.HandshakeContext(ctx)
			if clientErr != nil {
				b.Close()
			} else if name == "missing" {
				b.Close()
			}
			serverErr := <-done
			if (clientErr == nil && serverErr == nil) != (name == "ok") {
				t.Fatalf("client=%v server=%v", clientErr, serverErr)
			}
			if name == "ok" && (len(s.ConnectionState().VerifiedChains) == 0 || len(c.ConnectionState().VerifiedChains) == 0) {
				t.Fatal("no verified identities")
			}
		})
	}
}
