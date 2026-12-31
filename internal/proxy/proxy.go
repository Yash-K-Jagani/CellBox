package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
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
	// SecretHeaders maps domain -> headerName -> headerValue for host-side secret injection on HTTP/HTTPS requests.
	SecretHeaders map[string]map[string]string
	CA            *CA
	DialTimeout   time.Duration
	OnDecision    func(host string, allowed bool, reason string)
}

// Stats reports proxy allow/deny counts.
type Stats struct {
	Allowed int64 `json:"allowed"`
	Denied  int64 `json:"denied"`
}

// EgressEntry records a single outbound allow/deny decision made by the proxy.
type EgressEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Host      string    `json:"host"`
	Allowed   bool      `json:"allowed"`
	Reason    string    `json:"reason,omitempty"`
}

// AllowlistProxy is an HTTP/CONNECT proxy that enforces domain allowlists and blocks SSRF to private IPs.
type AllowlistProxy struct {
	mu             sync.RWMutex
	listenAddr     string
	allowedDomains []string
	secretHeaders  map[string]map[string]string
	ca             *CA
	dialTimeout    time.Duration
	onDecision     func(host string, allowed bool, reason string)
	allowedCount   atomic.Int64
	deniedCount    atomic.Int64
	egressMu       sync.RWMutex
	egressLog      []EgressEntry
	server         *http.Server
	ln             net.Listener
	// allowPrivateForTest is only for unit tests running local servers on 127.0.0.1.
	allowPrivateForTest bool
	dialContext         func(ctx context.Context, network, addr string) (net.Conn, error)
	upstreamTLSConfig   *tls.Config
	httpTransport       *http.Transport
}

// New creates an AllowlistProxy with the given configuration.
func New(cfg Config) *AllowlistProxy {
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	ca := cfg.CA
	if ca == nil && len(cfg.SecretHeaders) > 0 {
		ca, _ = NewEphemeralCA()
	}
	p := &AllowlistProxy{
		listenAddr:     cfg.ListenAddr,
		allowedDomains: normalizeDomains(cfg.AllowedDomains),
		secretHeaders:  cfg.SecretHeaders,
		ca:             ca,
		dialTimeout:    cfg.DialTimeout,
		onDecision:     cfg.OnDecision,
	}
	p.httpTransport = &http.Transport{
		MaxIdleConns:        64,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			h, prt, err := splitHostPort(addr, "80")
			if err != nil {
				return nil, err
			}
			return p.dialValidated(ctx, h, prt)
		},
	}
	return p
}

// CACertPEM returns the PEM-encoded CA certificate used for selective HTTPS secret injection.
func (p *AllowlistProxy) CACertPEM() []byte {
	if p.ca == nil {
		return nil
	}
	return p.ca.CertPEM()
}

// Stats returns the number of allowed and denied proxy requests.
func (p *AllowlistProxy) Stats() Stats {
	return Stats{
		Allowed: p.allowedCount.Load(),
		Denied:  p.deniedCount.Load(),
	}
}

// SetSecretHeader injects or updates a secret HTTP header for outbound requests to domain.
func (p *AllowlistProxy) SetSecretHeader(domain, header, value string) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" || header == "" {
		return
	}
	p.mu.Lock()
	if p.secretHeaders == nil {
		p.secretHeaders = make(map[string]map[string]string)
	}
	if p.secretHeaders[domain] == nil {
		p.secretHeaders[domain] = make(map[string]string)
	}
	p.secretHeaders[domain][header] = value
	p.mu.Unlock()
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

	if p.ca != nil && p.hasSecretsFor(host) {
		if !p.isDomainAllowed(host) {
			p.recordDecision(host, false, ErrHostNotAllowed.Error())
			http.Error(w, ErrHostNotAllowed.Error(), http.StatusForbidden)
			return
		}
		leaf, err := p.ca.SignHost(host)
		if err != nil {
			http.Error(w, "tls sign error", http.StatusInternalServerError)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijacking not supported", http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hijacker.Hijack()
		if err != nil {
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		tlsConn := tls.Server(clientConn, &tls.Config{
			Certificates: []tls.Certificate{*leaf},
			MinVersion:   tls.VersionTLS12,
		})
		go p.serveMITMConn(r.Context(), tlsConn, host, port)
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

func (p *AllowlistProxy) hasSecretsFor(host string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	_, ok := p.secretHeaders[strings.ToLower(strings.TrimSuffix(host, "."))]
	return ok
}

func (p *AllowlistProxy) serveMITMConn(ctx context.Context, clientTLS *tls.Conn, host, port string) {
	defer clientTLS.Close()
	if err := clientTLS.HandshakeContext(ctx); err != nil {
		return
	}
	br := bufio.NewReader(clientTLS)
	transport := &http.Transport{
		TLSClientConfig: p.upstreamTLSConfig,
		DialTLSContext: func(dCtx context.Context, network, addr string) (net.Conn, error) {
			rawConn, err := p.dialValidated(dCtx, host, port)
			if err != nil {
				return nil, err
			}
			tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
			if p.upstreamTLSConfig != nil {
				tlsCfg = p.upstreamTLSConfig.Clone()
				if tlsCfg.ServerName == "" {
					tlsCfg.ServerName = host
				}
			}
			uConn := tls.Client(rawConn, tlsCfg)
			if err := uConn.HandshakeContext(dCtx); err != nil {
				_ = rawConn.Close()
				return nil, err
			}
			return uConn, nil
		},
	}
	defer transport.CloseIdleConnections()

	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		req.URL.Scheme = "https"
		req.URL.Host = net.JoinHostPort(host, port)
		req.RequestURI = ""
		p.injectSecrets(host, req)

		resp, err := transport.RoundTrip(req)
		if err != nil {
			errResp := &http.Response{
				StatusCode: http.StatusBadGateway,
				ProtoMajor: 1,
				ProtoMinor: 1,
				Body:       io.NopCloser(strings.NewReader(err.Error())),
			}
			_ = errResp.Write(clientTLS)
			return
		}
		_ = resp.Write(clientTLS)
		_ = resp.Body.Close()
		if req.Close || resp.Close {
			return
		}
	}
}

func (p *AllowlistProxy) injectSecrets(host string, req *http.Request) {
	p.mu.RLock()
	if hdrs, ok := p.secretHeaders[strings.ToLower(strings.TrimSuffix(host, "."))]; ok {
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
	}
	p.mu.RUnlock()
}

func (p *AllowlistProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() {
		http.Error(w, "proxy requires absolute URL", http.StatusBadRequest)
		return
	}

	host, _, err := splitHostPort(r.URL.Host, "80")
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
	for _, h := range []string{
		"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailers", "Transfer-Encoding", "Upgrade",
	} {
		outReq.Header.Del(h)
	}

	// Inject host-side secret headers if configured for this domain.
	p.injectSecrets(host, outReq)

	resp, err := p.httpTransport.RoundTrip(outReq)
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
	p.egressMu.Lock()
	if len(p.egressLog) >= 500 {
		p.egressLog = p.egressLog[1:]
	}
	p.egressLog = append(p.egressLog, EgressEntry{
		Timestamp: time.Now().UTC(),
		Host:      host,
		Allowed:   allowed,
		Reason:    reason,
	})
	p.egressMu.Unlock()
	if p.onDecision != nil {
		p.onDecision(host, allowed, reason)
	}
}

// RecentEgress returns up to n most recent egress decisions (newest first).
func (p *AllowlistProxy) RecentEgress(n int) []EgressEntry {
	p.egressMu.RLock()
	defer p.egressMu.RUnlock()
	total := len(p.egressLog)
	if n <= 0 || n > total {
		n = total
	}
	out := make([]EgressEntry, 0, n)
	for i := total - 1; i >= total-n; i-- {
		out = append(out, p.egressLog[i])
	}
	return out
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
