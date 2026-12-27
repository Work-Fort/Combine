package webhook

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/config"
)

const (
	internalHost = "flow.example.invalid"
	externalHost = "hooks.example.invalid"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	dir  string
	file string
}

func writePEM(t *testing.T, path, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	ca := &testCA{cert: cert, key: key, dir: t.TempDir()}
	ca.file = filepath.Join(ca.dir, "ca.pem")
	writePEM(t, ca.file, "CERTIFICATE", der)
	return ca
}

// issue writes a certificate for names to file.crt and file.key.
func (ca *testCA) issue(t *testing.T, file string, names ...string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(ca.dir, file+".crt"), filepath.Join(ca.dir, file+".key")
	writePEM(t, certFile, "CERTIFICATE", der)
	writePEM(t, keyFile, "EC PRIVATE KEY", keyDER)
	return certFile, keyFile
}

// internalContext allows internalHost and has a client certificate for "combine".
func internalContext(t *testing.T, ca *testCA) context.Context {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Webhook.InternalHosts = []string{internalHost, "localhost"}
	cfg.Hive.Cert, cfg.Hive.Key = ca.issue(t, "client", "combine")
	cfg.Hive.CACert = ca.file
	return config.WithContext(t.Context(), cfg)
}

// resolveTo makes every DNS name resolve to ip.
func resolveTo(t *testing.T, ip string) {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr, typ := net.ParseIP(ip), byte(28)
	if ip4 := addr.To4(); ip4 != nil {
		addr, typ = ip4, 1
	}
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			end := 12 // the question follows the header
			for end < n && buf[end] != 0 {
				end += int(buf[end]) + 1
			}
			end += 5 // root label, type and class
			if end > n {
				continue
			}
			res := append([]byte{buf[0], buf[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, buf[12:end]...)
			if buf[end-3] == typ {
				res[7] = 1
				res = append(res, 0xc0, 12, 0, typ, 0, 1, 0, 0, 0, 0, 0, byte(len(addr)))
				res = append(res, addr...)
			}
			pc.WriteTo(res, from) //nolint:errcheck
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	t.Cleanup(func() { net.DefaultResolver = old; pc.Close() })
}

func post(ctx context.Context, target string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := fromContext(ctx).do(ctx, target, http.MethodPost, http.Header{}, strings.NewReader("{}"))
	if res != nil {
		res.Body.Close()
	}
	return err
}

func TestBlockedAddressesByHost(t *testing.T) {
	ctx := internalContext(t, newTestCA(t))
	for _, c := range []struct{ name, host, ip string }{
		{"external host on a private IPv6 address", externalHost, "fd12:3456:789a::2"},
		{"external host on a private IPv4 address", externalHost, "10.0.0.1"},
		{"subdomain of an allowed host", "a." + internalHost, "10.0.0.1"},
		{"allowed host on loopback", internalHost, "127.0.0.1"},
		{"allowed host on IPv6 loopback", internalHost, "::1"},
		{"allowed host on link-local metadata", internalHost, "169.254.169.254"},
		{"allowed host on private metadata", internalHost, "fd00:ec2::254"},
		{"allowed host on the unspecified address", internalHost, "0.0.0.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			resolveTo(t, c.ip)
			target := "https://" + c.host + ":17444/hook"
			if err := fromContext(ctx).CheckURL(ctx, target); !errors.Is(err, ErrPrivateIP) {
				t.Errorf("at creation: got error %v, want ErrPrivateIP", err)
			}
			if err := post(ctx, target); !errors.Is(err, ErrPrivateIP) {
				t.Errorf("at delivery: got error %v, want ErrPrivateIP", err)
			}
		})
	}
	if err := post(ctx, "https://localhost:1/hook"); !errors.Is(err, ErrPrivateIP) {
		t.Errorf("allowed localhost: got error %v, want ErrPrivateIP", err)
	}
}

func TestAllowedInternalHost(t *testing.T) {
	ctx := internalContext(t, newTestCA(t))
	resolveTo(t, "fd12:3456:789a::2")
	for _, target := range []string{"https://" + internalHost + ":17444/hook", "https://FLOW.Example.invalid/hook"} {
		if err := fromContext(ctx).CheckURL(ctx, target); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
	plain := "http://" + internalHost + "/hook"
	if err := fromContext(ctx).CheckURL(ctx, plain); !errors.Is(err, ErrInternalScheme) {
		t.Errorf("http at creation: got error %v, want ErrInternalScheme", err)
	}
	if err := post(ctx, plain); !errors.Is(err, ErrInternalScheme) {
		t.Errorf("http at delivery: got error %v, want ErrInternalScheme", err)
	}
}

func TestInternalDialAddress(t *testing.T) {
	for ip, blocked := range map[string]bool{
		"10.0.0.1": false, "172.16.0.1": false, "192.168.1.1": false, "100.64.0.1": false, "100.127.255.255": false,
		"fd12:3456:789a::2": false, "8.8.8.8": false, "2606:4700:4700::1111": false, "::ffff:10.0.0.1": false,
		"127.0.0.1": true, "::1": true, "::ffff:127.0.0.1": true, "0.0.0.0": true, "::": true,
		"169.254.169.254": true, "fe80::1": true, "fe80::1%eth0": true, "224.0.0.1": true, "ff02::1": true,
		"fd00:ec2::254": true, "fd20:ce::254": true, "100.100.100.200": true, "::ffff:100.100.100.200": true,
		"64:ff9b::a9fe:a9fe": true, "2002:7f00:1::1": true, "::7f00:1": true, "192.0.0.192": true, "255.255.255.255": true,
	} {
		err := checkInternalDialAddress("tcp", net.JoinHostPort(ip, "443"), nil)
		if errors.Is(err, ErrPrivateIP) != blocked {
			t.Errorf("%s: got error %v, want blocked %t", ip, err, blocked)
		}
	}
}

// startReceiver starts a TLS server for both hosts, which says which client
// certificate it got.
func startReceiver(t *testing.T, ca *testCA) *httptest.Server {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(ca.issue(t, "server", internalHost, externalHost))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := "none"
		if len(r.TLS.PeerCertificates) > 0 {
			name = r.TLS.PeerCertificates[0].DNSNames[0]
		}
		io.WriteString(w, name+" "+r.TLS.ServerName+" "+r.Host) //nolint:errcheck
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// deliver sends a request with the client chosen for host, but connects to srv,
// since the address checks refuse loopback. change may adjust the transport.
func deliver(ctx context.Context, t *testing.T, srv *httptest.Server, host string, change func(*http.Transport)) (string, error) {
	t.Helper()
	u := &url.URL{Scheme: "https", Host: host + ":17444", Path: "/hook"}
	client, err := fromContext(ctx).clientFor(u)
	if err != nil {
		t.Fatal(err)
	}
	tr := client.Transport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	if change != nil {
		change(tr)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return string(body), err
}

func TestClientCertificateOnlyForInternalHosts(t *testing.T) {
	ca := newTestCA(t)
	ctx := internalContext(t, ca)
	srv := startReceiver(t, ca)

	got, err := deliver(ctx, t, srv, internalHost, nil)
	if want := "combine " + internalHost + " " + internalHost + ":17444"; err != nil || got != want {
		t.Errorf("internal host: got %q, %v, want %q", got, err, want)
	}

	var unknown x509.UnknownAuthorityError
	if _, err := deliver(ctx, t, srv, externalHost, nil); !errors.As(err, &unknown) {
		t.Errorf("external host: got error %v, want the internal CA not to be trusted", err)
	}
	// Even a server that it trusts gets no certificate.
	got, err = deliver(ctx, t, srv, externalHost, func(tr *http.Transport) {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		tr.TLSClientConfig.RootCAs = x509.NewCertPool()
		tr.TLSClientConfig.RootCAs.AddCert(ca.cert)
	})
	if err != nil || !strings.HasPrefix(got, "none ") {
		t.Errorf("external host: got %q, %v, want no client certificate", got, err)
	}
}

func TestInternalClientReloadsCertificate(t *testing.T) {
	ca := newTestCA(t)
	ctx := internalContext(t, ca)
	srv := startReceiver(t, ca)
	ca.issue(t, "client", "combine-rotated")
	if got, err := deliver(ctx, t, srv, internalHost, nil); err != nil || !strings.HasPrefix(got, "combine-rotated ") {
		t.Errorf("got %q, %v, want the rotated certificate", got, err)
	}
	if err := os.Remove(config.FromContext(ctx).Hive.Key); err != nil {
		t.Fatal(err)
	}
	if err := post(ctx, "https://"+internalHost+"/hook"); err == nil || !strings.Contains(err.Error(), "client keypair") {
		t.Errorf("without a key: got error %v", err)
	}
}

// A Unicode name that folds to a listed one is a different domain once dialed
// (IDNA), so it must not count as listed.
func TestInternalHostNeedsASCII(t *testing.T) {
	ctx := internalContext(t, newTestCA(t))
	if !fromContext(ctx).isInternalHost("FLOW.example.invalid") {
		t.Error("listed host in upper case not matched")
	}
	for _, raw := range []string{"https://flow.example.İnvalid/x", "https://flow.example.%C4%B0nvalid/x", "https://FLOW.EXAMPLE.İNVALID/x"} {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if fromContext(ctx).isInternalHost(u.Hostname()) {
			t.Errorf("%s counts as listed", raw)
		}
	}
	for _, ip := range []string{"fd00:ec2::23", "fd00:ec2::254", "fd00:ec2:1::1"} {
		if !isBlockedForInternalHost(net.ParseIP(ip)) {
			t.Errorf("%s is not blocked", ip)
		}
	}
	if isBlockedForInternalHost(net.ParseIP("fd12::1")) {
		t.Error("fd12::1 is blocked")
	}
}
