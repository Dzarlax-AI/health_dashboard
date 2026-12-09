package apnspush

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRelayInternalAddr(t *testing.T) {
	for _, ok := range []string{"10.88.0.114:443", "172.16.5.4:8443", "192.168.1.2:443", "[fd00::1]:443", " 10.0.0.1:443 "} {
		if _, err := ValidateRelayInternalAddr(ok); err != nil {
			t.Errorf("ValidateRelayInternalAddr(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "10.88.0.114", "push.dzarlax.dev:443", "8.8.8.8:443", "127.0.0.1:443", "[::1]:443",
		"169.254.169.254:80", "0.0.0.0:443", "100.64.0.1:443", "[fe80::1%eth0]:443", "[fd00:ec2::254]:80", "10.0.0.1:0", "https://10.0.0.1:443"} {
		if _, err := ValidateRelayInternalAddr(bad); err == nil {
			t.Errorf("ValidateRelayInternalAddr(%q) accepted", bad)
		}
	}
}

func TestLoadTransportFromEnvRejectsBadInternalAddr(t *testing.T) {
	t.Setenv("APNS_RELAY_URL", "https://push.dzarlax.dev")
	t.Setenv("APNS_RELAY_INTERNAL_ADDR", "8.8.8.8:443")
	if cfg, err := LoadTransportFromEnv(); err == nil {
		t.Fatalf("LoadTransportFromEnv accepted a public pinned address: %+v", cfg)
	}
}

func TestLoadTransportFromEnvWithoutInternalAddrKeepsPublicDial(t *testing.T) {
	t.Setenv("APNS_RELAY_URL", "https://push.dzarlax.dev")
	t.Setenv("APNS_RELAY_INTERNAL_ADDR", "")
	cfg, err := LoadTransportFromEnv()
	if err != nil || cfg == nil || cfg.RelayClient == nil {
		t.Fatalf("LoadTransportFromEnv: %+v, %v", cfg, err)
	}
	tr := cfg.RelayClient.Client.Transport.(*http.Transport)
	if _, err := tr.DialContext(context.Background(), "tcp", "10.88.0.114:443"); err == nil || !strings.Contains(err.Error(), "public") {
		t.Fatalf("public-only dial reached a private address: %v", err)
	}
}

// The pinned transport reaches a local TLS server at the pinned address while
// the URL keeps the relay hostname: TLS verifies the certificate for that
// hostname, and dials for any other host are refused.
func TestPinnedRelayDialsOnlyPinnedAddrAndVerifiesHost(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Host)
	}))
	srv.StartTLS()
	defer srv.Close()
	// httptest's certificate is valid for example.com and 127.0.0.1.
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	client, err := NewRelayClient("https://example.com:"+port, DefaultTopic, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PinRelayInternalAddr("10.0.0.1:" + port); err != nil {
		t.Fatal(err)
	}
	tr := client.Client.Transport.(*http.Transport)
	pinnedDial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		// Run the real pinned check, then redirect 10.0.0.1 to the loopback test server.
		conn, err := pinnedDial(ctx, network, address)
		if conn != nil {
			conn.Close()
		}
		if err != nil && strings.Contains(err.Error(), "refused: only") {
			return nil, err
		}
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}

	resp, err := client.Client.Get(client.RelayURL + "/")
	if err != nil {
		t.Fatalf("GET via pinned address: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "example.com:"+port {
		t.Fatalf("Host header %q", body)
	}

	// A dial for a different host is refused by the pinned dialer itself.
	if _, err := pinnedDial(context.Background(), "tcp", "evil.example.org:"+port); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("pinned dial accepted another host: %v", err)
	}
	if _, err := pinnedDial(context.Background(), "tcp", "example.com:1"); err == nil {
		t.Fatal("pinned dial accepted another port")
	}

	// A certificate for another hostname fails verification.
	bad, _ := NewRelayClient("https://push.dzarlax.dev:"+port, DefaultTopic, false)
	if err := bad.PinRelayInternalAddr("10.0.0.1:" + port); err != nil {
		t.Fatal(err)
	}
	btr := bad.Client.Transport.(*http.Transport)
	btr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	btr.TLSClientConfig = &tls.Config{RootCAs: pool}
	if _, err := bad.Client.Get(bad.RelayURL + "/"); err == nil {
		t.Fatal("TLS accepted a certificate for another hostname")
	}
}
