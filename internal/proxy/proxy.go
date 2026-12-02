package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrHostNotAllowed = errors.New("host not in allowlist")
	ErrBlockedIP      = errors.New("resolved IP is private, loopback, or reserved")
)

// Config configures the egress allowlist proxy.
type Config struct {
	ListenAddr     string
	AllowedDomains []string
	// SecretHeaders maps domain -> headerName -> headerValue for host-side secret injection on HTTP requests.
	SecretHeaders map[string]map[string]string
	DialTimeout   time.Duration
	OnDecision    func(host string, allowed bool, reason string)
}

// Stats reports proxy allow/deny counts.
type Stats struct {
	Allowed int64 `json:"allowed"`
	Denied  int64 `json:"denied"`
}

// AllowlistProxy is an HTTP/CONNECT proxy that enforces domain allowlists and blocks SSRF to private IPs.
type AllowlistProxy struct {
	mu             sync.RWMutex
	listenAddr     string
	allowedDomains []string
	secretHeaders  map[string]map[string]string
	dialTimeout    time.Duration
	onDecision     func(host string, allowed bool, reason string)
	allowedCount   atomic.Int64
	deniedCount    atomic.Int64
	server         *http.Server
	ln             net.Listener
	// allowPrivateForTest is only for unit tests running local servers on 127.0.0.1.
	allowPrivateForTest bool
	dialContext         func(ctx context.Context, network, addr string) (net.Conn, error)
}

// New creates an AllowlistProxy with the given configuration.
func New(cfg Config) *AllowlistProxy {
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	return &AllowlistProxy{
		listenAddr:     cfg.ListenAddr,
		allowedDomains: normalizeDomains(cfg.AllowedDomains),
		secretHeaders:  cfg.SecretHeaders,
		dialTimeout:    cfg.DialTimeout,
		onDecision:     cfg.OnDecision,
	}
}

// Stats returns the number of allowed and denied proxy requests.
func (p *AllowlistProxy) Stats() Stats {
	return Stats{
		Allowed: p.allowedCount.Load(),
		Denied:  p.deniedCount.Load(),
	}
}

// Start begins listening and serving proxy requests.
func (p *AllowlistProxy) Start() error {
	ln, err := net.Listen("tcp", p.listenAddr)
	if err != nil {
		return fmt.Errorf("listen proxy: %w", err)
	}
	p.ln = ln
	p.server = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		_ = p.server.Serve(ln)
	}()
	return nil
}

// Addr returns the bound listener address (available after Start).
func (p *AllowlistProxy) Addr() string {
	if p.ln == nil {
		return ""
	}
	return p.ln.Addr().String()
}

// Shutdown gracefully stops the proxy server.
func (p *AllowlistProxy) Shutdown(ctx context.Context) error {
	if p.server == nil {
		return nil
	}
	return p.server.Shutdown(ctx)
}

// SetAllowedDomains updates the domain allowlist at runtime.
func (p *AllowlistProxy) SetAllowedDomains(domains []string) {
	p.mu.Lock()
	p.allowedDomains = normalizeDomains(domains)
	p.mu.Unlock()
}

func (p *AllowlistProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *AllowlistProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	host, port, err := splitHostPort(r.Host, "443")
	if err != nil {
		http.Error(w, "invalid host", http.StatusBadRequest)
		return
	}

	targetConn, err := p.dialValidated(r.Context(), host, port)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrHostNotAllowed) || errors.Is(err, ErrBlockedIP) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = targetConn.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}

	clientConn, _, err := hijacker.Hijack()
	if err != nil {
		_ = targetConn.Close()
		return
	}

	_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	go func() {
		defer targetConn.Close()
		defer clientConn.Close()
		_, _ = io.Copy(targetConn, clientConn)
	}()
	go func() {
		defer targetConn.Close()
		defer clientConn.Close()
		_, _ = io.Copy(clientConn, targetConn)
	}()
}

func (p *AllowlistProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() {
		http.Error(w, "proxy requires absolute URL", http.StatusBadRequest)
		return
	}

	host, port, err := splitHostPort(r.URL.Host, "80")
	if err != nil {
		http.Error(w, "invalid target host", http.StatusBadRequest)
		return
	}

	if !p.isDomainAllowed(host) {
		p.recordDecision(host, false, ErrHostNotAllowed.Error())
		http.Error(w, ErrHostNotAllowed.Error(), http.StatusForbidden)
		return
	}

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authenticate")
	outReq.Header.Del("Proxy-Authorization")

	// Inject host-side secret headers if configured for this domain.
	p.mu.RLock()
	if hdrs, ok := p.secretHeaders[strings.ToLower(host)]; ok {
		for k, v := range hdrs {
			outReq.Header.Set(k, v)
		}
	}
	p.mu.RUnlock()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			h, prt, err := splitHostPort(addr, port)
			if err != nil {
				return nil, err
			}
			return p.dialValidated(ctx, h, prt)
		},
	}
	defer transport.CloseIdleConnections()

	resp, err := transport.RoundTrip(outReq)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrHostNotAllowed) || errors.Is(err, ErrBlockedIP) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}
	defer resp.Body.Close()

	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *AllowlistProxy) recordDecision(host string, allowed bool, reason string) {
	if allowed {
		p.allowedCount.Add(1)
	} else {
		p.deniedCount.Add(1)
	}
	if p.onDecision != nil {
		p.onDecision(host, allowed, reason)
	}
}

func (p *AllowlistProxy) dialValidated(ctx context.Context, host, port string) (net.Conn, error) {
	if !p.isDomainAllowed(host) {
		p.recordDecision(host, false, ErrHostNotAllowed.Error())
		return nil, fmt.Errorf("%w: %s", ErrHostNotAllowed, host)
	}

	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		p.recordDecision(host, false, err.Error())
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(ips) == 0 {
		p.recordDecision(host, false, "no IPs resolved")
		return nil, fmt.Errorf("no IPs resolved for %s", host)
	}

	var validIP netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if !p.allowPrivateForTest && isBlockedIP(ip) {
			p.recordDecision(host, false, ErrBlockedIP.Error())
			return nil, fmt.Errorf("%w: %s (%s)", ErrBlockedIP, host, ip.String())
		}
		if !validIP.IsValid() {
			validIP = ip
		}
	}

	p.recordDecision(host, true, "allowed")
	if p.dialContext != nil {
		return p.dialContext(ctx, "tcp", net.JoinHostPort(validIP.String(), port))
	}
	dialer := &net.Dialer{Timeout: p.dialTimeout}
	return dialer.DialContext(ctx, "tcp", net.JoinHostPort(validIP.String(), port))
}

func (p *AllowlistProxy) isDomainAllowed(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	p.mu.RLock()
	defer p.mu.RUnlock()

	for _, pattern := range p.allowedDomains {
		if pattern == h {
			return true
		}
		if strings.HasPrefix(pattern, "*.") {
			suffix := pattern[1:] // ".example.com"
			if strings.HasSuffix(h, suffix) && len(h) > len(suffix) {
				return true
			}
		}
	}
	return false
}

func isBlockedIP(ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	// Block CGNAT 100.64.0.0/10
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	return cgnat.Contains(ip)
}

func normalizeDomains(domains []string) []string {
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(d, ".")))
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

func splitHostPort(hostport, defaultPort string) (string, string, error) {
	if !strings.Contains(hostport, ":") {
		return hostport, defaultPort, nil
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		// Might be bare IPv6 without brackets/port
		if _, parseErr := netip.ParseAddr(hostport); parseErr == nil {
			return hostport, defaultPort, nil
		}
		return "", "", err
	}
	if port == "" {
		port = defaultPort
	}
	return host, port, nil
}
