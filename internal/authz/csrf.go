package authz

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// BridgePrincipal is the subject name reported for pi children.
const BridgePrincipal = "bridge"

// UserPrincipal is the subject name for authenticated humans.
const UserPrincipal = "user"

// bridgeExact and bridgePrefixes are the endpoints a pi child needs. The
// token grants nothing else (auth management, policy edits, model config
// and space administration stay with the user). /api/search is exact: a
// prefix would also admit /api/search/spaces/* (build/activate/delete),
// which only users may drive.
var bridgeExact = []string{
	"/api/search",
	"/api/library/media",
	"/api/library/folders",
	"/api/tos/get",
	"/api/tos/cli",
}

var bridgePrefixes = []string{
	"/api/bridge/",
	"/api/fs/",
}

// BridgeAllowed reports whether a path is within the bridge token scope.
func BridgeAllowed(path string) bool {
	for _, p := range bridgeExact {
		if path == p {
			return true
		}
	}
	for _, p := range bridgePrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// CSRF validates a state-changing request from a human principal: it must
// carry the custom client header (cross-site simple forms cannot carry it,
// and it triggers a CORS preflight we never answer) plus a same-origin
// Origin / Sec-Fetch-Site. Bridge-token requests skip CSRF: the token
// cannot appear in a cross-site form. clientHeader is the HTTP header
// name (wire detail owned by the caller, e.g. X-Pagent-Client).
func CSRF(r *http.Request, principal, clientHeader string) bool {
	if principal == BridgePrincipal {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if r.Header.Get(clientHeader) == "" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && !SameHost(o, r.Host) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	return true
}

// SameHost reports whether an Origin header points at the request host.
// Ports are compared when both sides carry one; a proxy that strips the
// port from Host still passes as long as the hostname matches exactly.
func SameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Host == host {
		return true
	}
	oh, op := u.Hostname(), u.Port()
	hh, hp := splitHostPort(host)
	return oh != "" && oh == hh && (op == "" || hp == "" || op == hp)
}

func splitHostPort(host string) (string, string) {
	if h, p, err := net.SplitHostPort(host); err == nil {
		return h, p
	}
	return host, ""
}
