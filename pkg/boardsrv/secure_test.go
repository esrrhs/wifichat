package boardsrv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func TestJoinTokenRequired(t *testing.T) {
	s := New(Config{
		Listen:     "127.0.0.1:0",
		FrameLen:   32,
		MaxMembers: 4,
		JoinToken:  "admit-me",
		Logger:     func(string, ...any) {},
	})
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve() }()
	t.Cleanup(func() { _ = s.Close() })

	_, err := DialOpts(context.Background(), DialOptions{
		Addr: s.Addr(), Room: "lobby", ID: "nope", Role: RoleWriter, DisableReconnect: true,
	})
	if err == nil || !strings.Contains(err.Error(), "BADTOKEN") {
		t.Fatalf("expected BADTOKEN, got %v", err)
	}

	ok, err := DialOpts(context.Background(), DialOptions{
		Addr: s.Addr(), Room: "lobby", ID: "yes", Role: RoleWriter, Token: "admit-me", DisableReconnect: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ok.Close()
	if ok.FrameLen() != 32 {
		t.Fatalf("frame_len=%d", ok.FrameLen())
	}
}

func TestTLSDialAndHTTP(t *testing.T) {
	cert, err := selfSignedCert()
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Listen:   "127.0.0.1:0",
		FrameLen: 64,
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		},
		Logger: func(string, ...any) {},
	})
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve() }()
	t.Cleanup(func() { _ = s.Close() })

	cli, err := DialOpts(context.Background(), DialOptions{
		Addr: s.Addr(), Room: "secure", ID: "alice", Role: RoleWriter,
		TLS:              &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
		DisableReconnect: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if cli.FrameLen() != 64 {
		t.Fatalf("frame_len=%d", cli.FrameLen())
	}
	if err := cli.Write(context.Background(), [][]byte{[]byte("tls-ok")}); err != nil {
		t.Fatal(err)
	}

	tr := &httpTLSTransport{addr: s.Addr()}
	body, err := tr.get("/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(body) != "ok" {
		t.Fatalf("healthz %q", body)
	}
}

func TestAutoReconnectAfterDrop(t *testing.T) {
	s := startServer(t, 32, 4)
	alice, err := DialOpts(context.Background(), DialOptions{
		Addr: s.Addr(), Room: "re", ID: "alice", Role: RoleWriter,
		MinBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	bob, err := DialOpts(context.Background(), DialOptions{
		Addr: s.Addr(), Room: "re", ID: "bob", Role: RoleWriter, DisableReconnect: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bob.Close()

	if err := alice.Write(context.Background(), [][]byte{[]byte("before")}); err != nil {
		t.Fatal(err)
	}
	waitBoard(t, bob, "alice", "before")

	// Force-drop alice's TCP connection without calling Close(), so reconnect runs.
	alice.mu.Lock()
	conn := alice.conn
	alice.mu.Unlock()
	if conn == nil {
		t.Fatal("no conn")
	}
	_ = conn.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := alice.Write(context.Background(), [][]byte{[]byte("after")}); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitBoard(t, bob, "alice", "after")
}

type httpTLSTransport struct{ addr string }

func (h httpTLSTransport) get(path string) (string, error) {
	conn, err := tls.Dial("tcp", h.addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	req := "GET " + path + " HTTP/1.0\r\nHost: localhost\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		return "", err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if n == 0 && err != nil {
		return "", err
	}
	raw := string(buf[:n])
	if i := strings.Index(raw, "\r\n\r\n"); i >= 0 {
		return raw[i+4:], nil
	}
	return raw, nil
}

func selfSignedCert() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return tls.X509KeyPair(certPEM, keyPEM)
}
