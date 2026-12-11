package remote

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// selfSigned returns a certificate for names and a pool that trusts it.
func selfSigned(t *testing.T, names ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// fakeFTPS answers just enough of FTP with explicit TLS for a login.
func fakeFTPS(t *testing.T, cert tls.Certificate) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFTP(c, cert)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func serveFTP(c net.Conn, cert tls.Certificate) {
	defer c.Close()
	rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
	say := func(s string) { rw.WriteString(s + "\r\n"); rw.Flush() }
	say("220 fake ready")
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.Fields(strings.TrimSpace(line) + " x")[0])
		switch cmd {
		case "AUTH":
			say("234 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
			if tc.Handshake() != nil {
				return
			}
			c = tc
			rw = bufio.NewReadWriter(bufio.NewReader(tc), bufio.NewWriter(tc))
		case "USER":
			say("331 password please")
		case "PASS":
			say("230 logged in")
		case "FEAT":
			say("211-Features:\r\n UTF8\r\n211 End")
		case "PWD":
			say(`257 "/" is the current directory`)
		case "QUIT":
			say("221 bye")
			return
		default:
			say("200 ok")
		}
	}
}

func dialFake(t *testing.T, proto, serverName string, port int, pool *x509.CertPool) (Client, []string, error) {
	var warns []string
	tg := Endpoint{Protocol: proto, Host: "127.0.0.1", Port: port, User: "u", TLSServerName: serverName, VerifyTLS: true}
	c, err := Dial(context.Background(), Options{
		Endpoint: tg, RootCAs: pool, Timeout: 5 * time.Second,
		Password: func() (string, error) { return "pw", nil },
		Warn:     func(s string) { warns = append(warns, s) },
	})
	return c, warns, err
}

func TestTLSServerNameVerifiesCertificateForAnotherName(t *testing.T) {
	cert, pool := selfSigned(t, "ftp.provider.invalid", "www.provider.invalid")
	port := fakeFTPS(t, cert)

	_, _, err := dialFake(t, FTPS, "", port, pool)
	if err == nil || !strings.Contains(err.Error(), "issued for ftp.provider.invalid, www.provider.invalid, not for 127.0.0.1") ||
		!strings.Contains(err.Error(), `tls_server_name = "ftp.provider.invalid"`) {
		t.Fatalf("ftps by IP should fail and name the certificate's names, got %v", err)
	}

	c, warns, err := dialFake(t, FTPS, "ftp.provider.invalid", port, pool)
	if err != nil {
		t.Fatalf("with tls_server_name: %v", err)
	}
	defer c.Close()
	if c.Security() != "FTP over explicit TLS (verified)" || len(warns) != 0 {
		t.Errorf("security %q, warnings %v", c.Security(), warns)
	}
}

func TestPlainFTPWarningNamesTheCertificate(t *testing.T) {
	cert, pool := selfSigned(t, "ftp.provider.invalid")
	port := fakeFTPS(t, cert)
	c, warns, err := dialFake(t, FTP, "", port, pool)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if len(warns) != 1 || !strings.Contains(warns[0], "issued for ftp.provider.invalid, not for 127.0.0.1") ||
		!strings.Contains(warns[0], "tls_server_name") || !strings.Contains(c.Security(), "not verified") {
		t.Errorf("security %q, warnings %v", c.Security(), warns)
	}
	if strings.Contains(strconv.Quote(warns[0]), "x509:") {
		t.Errorf("the warning should explain, not quote Go's error: %s", warns[0])
	}
}

func TestCertNameIsOfferedOnlyForATrustedChain(t *testing.T) {
	cert, pool := selfSigned(t, "*.cdn.invalid", "ftp.provider.invalid")
	port := fakeFTPS(t, cert)
	dial := func(proto string, roots *x509.CertPool) (names []string, err error) {
		tg := Endpoint{Protocol: proto, Host: "127.0.0.1", Port: port, User: "u", VerifyTLS: true}
		c, err := Dial(context.Background(), Options{Endpoint: tg, RootCAs: roots, Timeout: 5 * time.Second,
			Password: func() (string, error) { return "pw", nil }, Warn: func(string) {},
			CertName: func(n string) { names = append(names, n) }})
		if c != nil {
			c.Close()
		}
		return names, err
	}
	for _, proto := range []string{FTP, FTPS} {
		if names, _ := dial(proto, pool); len(names) != 1 || names[0] != "ftp.provider.invalid" {
			t.Errorf("%s, trusted chain: offered %v", proto, names)
		}
	}
	untrusted := x509.NewCertPool() // trusts nothing
	names, err := dial(FTPS, untrusted)
	if len(names) != 0 || err == nil || !strings.Contains(err.Error(), "not trusted either") {
		t.Errorf("untrusted chain: offered %v, err %v", names, err)
	}
}
