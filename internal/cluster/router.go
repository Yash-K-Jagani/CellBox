package cluster

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
)

// Router tracks sticky sandboxID -> worker base URL mappings and reverse-proxies requests.
type Router struct {
	mu     sync.RWMutex
	routes map[string]string // sandboxID -> workerAddr
}

// NewRouter creates a cluster sticky Router.
func NewRouter() *Router {
	return &Router{
		routes: make(map[string]string),
	}
}

// Bind associates a sandboxID with a remote worker address.
func (rt *Router) Bind(sandboxID, workerAddr string) {
	rt.mu.Lock()
	rt.routes[sandboxID] = workerAddr
	rt.mu.Unlock()
}

// Unbind removes a sandboxID route.
func (rt *Router) Unbind(sandboxID string) {
	rt.mu.Lock()
	delete(rt.routes, sandboxID)
	rt.mu.Unlock()
}

// UnbindWorker removes all routes pointing to workerAddr.
func (rt *Router) UnbindWorker(workerAddr string) int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	removed := 0
	for id, addr := range rt.routes {
		if addr == workerAddr {
			delete(rt.routes, id)
			removed++
		}
	}
	return removed
}

// Lookup returns the worker address owning sandboxID, if remote.
func (rt *Router) Lookup(sandboxID string) (string, bool) {
	rt.mu.RLock()
	addr, ok := rt.routes[sandboxID]
	rt.mu.RUnlock()
	return addr, ok
}

// ProxyRequest forwards an HTTP request to the target worker base URL.
func ProxyRequest(w http.ResponseWriter, r *http.Request, targetBase string) bool {
	u, err := url.Parse(targetBase)
	if err != nil {
		return false
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ServeHTTP(w, r)
	return true
}
