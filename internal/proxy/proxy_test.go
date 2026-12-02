package proxy

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestDomainAllowlistMatching(t *testing.T) {
	p := New(Config{
		AllowedDomains: []string{"pypi.org", "*.github.com"},
	})

	if !p.isDomainAllowed("pypi.org") {
		t.Fatalf("expected pypi.org to be allowed")
	}
	if !p.isDomainAllowed("api.github.com") {
		t.Fatalf("expected api.github.com to match *.github.com")
	}
	if p.isDomainAllowed("github.com") {
		t.Fatalf("expected bare github.com not to match *.github.com")
	}
	if p.isDomainAllowed("evil.com") {
		t.Fatalf("expected evil.com to be denied")
	}
}

func TestBlockedIPs(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.0.5",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"::1",
	}
	for _, s := range blocked {
		ip := netip.MustParseAddr(s)
		if !isBlockedIP(ip) {
			t.Fatalf("expected %s to be blocked", s)
		}
	}

	if isBlockedIP(netip.MustParseAddr("8.8.8.8")) {
		t.Fatalf("expected 8.8.8.8 to be allowed")
	}
}

func TestProxySecretInjectionAndDenial(t *testing.T) {
	var gotAuth string
	p := New(Config{
		AllowedDomains: []string{"127.0.0.1"},
		SecretHeaders: map[string]map[string]string{
			"127.0.0.1": {"Authorization": "Bearer secret-token"},
		},
	})
	p.allowPrivateForTest = true
	p.dialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			req, err := http.ReadRequest(bufio.NewReader(serverConn))
			if err != nil {
				return
			}
			gotAuth = req.Header.Get("Authorization")
			resp := &http.Response{
				StatusCode: http.StatusOK,
				ProtoMajor: 1,
				ProtoMinor: 1,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("upstream-ok")),
			}
			_ = resp.Write(serverConn)
		}()
		return clientConn, nil
	}

	// Allowed host should succeed and receive injected Authorization header
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/v1/test", nil)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "upstream-ok" {
		t.Fatalf("unexpected response: %d %q", rec.Code, rec.Body.String())
	}
	if gotAuth != "Bearer secret-token" {
		t.Fatalf("expected injected Authorization header, got %q", gotAuth)
	}

	// Disallowed host should return 403 Forbidden
	req2 := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for disallowed host, got %d", rec2.Code)
	}
}
