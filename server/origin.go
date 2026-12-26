package server

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode"
)

// originPolicy decides which requests are refused because of where they
// come from (Config.AllowedOrigins) or which name they were sent to
// (Config.AllowedHosts), before anything of them is read.
type originPolicy struct {
	cross   http.CrossOriginProtection
	allowed map[string]bool // origins, as a browser writes them
	hosts   map[string]bool // lower case, with or without port; nil: any
}

func newOriginPolicy(cfg Config) (*originPolicy, error) {
	p := &originPolicy{allowed: map[string]bool{}}
	for _, o := range cfg.AllowedOrigins {
		origin, err := canonicalOrigin(o)
		if err != nil {
			return nil, fmt.Errorf("server: Config.AllowedOrigins: %w", err)
		}
		if err := p.cross.AddTrustedOrigin(origin); err != nil {
			return nil, fmt.Errorf("server: Config.AllowedOrigins: %w", err)
		}
		p.allowed[origin] = true
	}
	if len(cfg.AllowedHosts) > 0 {
		p.hosts = map[string]bool{}
	}
	for _, host := range cfg.AllowedHosts {
		u, err := url.Parse("//" + host)
		if err != nil || host == "" || u.Host != host || !plainHost(host) ||
			strings.Count(host, ":") > 1 && !strings.HasPrefix(host, "[") {
			return nil, fmt.Errorf("server: Config.AllowedHosts: %q is not a host name or address, optionally with a port; "+
				"wildcards are not supported, an IPv6 address needs brackets, and other names than ASCII their xn-- form", host)
		}
		p.hosts[strings.ToLower(host)] = true
	}
	return p, nil
}

// plainHost reports whether host can turn up in a header at all, where
// other names than ASCII have been encoded.
func plainHost(host string) bool {
	return !strings.ContainsFunc(host, func(r rune) bool { return r == '*' || r > unicode.MaxASCII })
}

// canonicalOrigin returns o the way browsers write an Origin header, which
// is what it is compared to: lower case, and without the scheme's own port.
func canonicalOrigin(o string) (string, error) {
	u, err := url.Parse(o)
	if err != nil || u.Scheme == "" || u.Host == "" || o != u.Scheme+"://"+u.Host && !strings.EqualFold(o, u.Scheme+"://"+u.Host) {
		return "", fmt.Errorf("%q is not an origin of the form scheme://host[:port]", o)
	}
	if !plainHost(u.Host) {
		return "", fmt.Errorf("%q can never match: wildcards are not supported, and browsers send the ASCII form of a name (xn--...)", o)
	}
	host := strings.ToLower(u.Host)
	switch u.Scheme {
	case "http":
		host = strings.TrimSuffix(host, ":80")
	case "https":
		host = strings.TrimSuffix(host, ":443")
	}
	return u.Scheme + "://" + host, nil
}

// hostAllowed checks the host the client addressed.
func (p *originPolicy) hostAllowed(host string) bool {
	if p.hosts == nil {
		return true
	}
	host = strings.ToLower(host)
	if p.hosts[host] {
		return true
	}
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		// Without a port: clients leave out that of the scheme.
		return p.hosts[host+":80"] || p.hosts[host+":443"]
	}
	if strings.Contains(name, ":") {
		name = "[" + name + "]"
	}
	return p.hosts[name]
}

// admitOrigin answers a request itself, and returns false, if it may not
// come from where it comes from, or if it is a browser asking whether it
// may.
//
// A client that is not a browser sends neither Origin nor Sec-Fetch-Site
// and passes. The check is http.CrossOriginProtection's.
func (h *Handler) admitOrigin(w http.ResponseWriter, r *http.Request) bool {
	refuse := func(cause, msg, key, value string) bool {
		h.metrics.IncRequestError("unknown", cause)
		h.log.Warn("request refused: "+msg, key, truncateText(value, 256), "remote", r.RemoteAddr)
		http.Error(w, msg, http.StatusForbidden)
		return false
	}
	if !h.origins.hostAllowed(r.Host) {
		return refuse("host_not_allowed", "this server is not to be addressed by that host name", "host", r.Host)
	}
	if origin := r.Header.Get("Origin"); h.origins.allowed[origin] {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, SOAPAction")
			w.WriteHeader(http.StatusNoContent)
			return false
		}
	}
	if err := h.origins.cross.Check(r); err != nil {
		return refuse("cross_origin", "cross-origin request from a browser", "origin", r.Header.Get("Origin"))
	}
	return true
}
