package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
)

// guard decides who may use the API, before any handler runs. Web pages in a
// local browser can reach a loopback server, so being local is not enough.
type guard struct {
	next       http.Handler
	listenHost string
	loopback   bool
	token      string
}

func newGuard(next http.Handler, address, token string) guard {
	host, _, _ := net.SplitHostPort(address)
	return guard{next: next, listenHost: host, loopback: config.IsLoopback(address), token: token}
}

func (g guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case !g.allowsHost(r.Host):
		writeError(w, http.StatusForbidden, "host_forbidden", "The Host header does not name this server.")
	case !allowsOrigin(r):
		writeError(w, http.StatusForbidden, "origin_forbidden", "Requests from other web sites are not allowed.")
	case g.token != "" && r.URL.Path != "/health" && !g.hasToken(r):
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "A valid API token is required.")
	default:
		g.next.ServeHTTP(w, r)
	}
}

// allowsHost stops DNS rebinding, where a web site's own name resolves to this
// server. Such a request always carries that name, never an IP address.
func (g guard) allowsHost(value string) bool {
	host := value
	if name, _, err := net.SplitHostPort(value); err == nil {
		host = name
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || !g.loopback
	}
	return !g.loopback && host != "" && strings.EqualFold(host, g.listenHost)
}

// allowsOrigin accepts clients that are not browsers and pages of this server.
func allowsOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "none", "same-origin":
	default:
		return false
	}
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	origin, err := url.Parse(values[0])
	return len(values) == 1 && err == nil && (origin.Scheme == "http" || origin.Scheme == "https") && strings.EqualFold(origin.Host, r.Host)
}

func (g guard) hasToken(r *http.Request) bool {
	scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	got, want := sha256.Sum256([]byte(value)), sha256.Sum256([]byte(g.token))
	return strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(got[:], want[:]) == 1
}
