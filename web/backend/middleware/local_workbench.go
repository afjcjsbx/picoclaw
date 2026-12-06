package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/sipeed/picoclaw/pkg/gatewayipc"
)

// StripLocalWorkbenchHeader removes a client-supplied gateway IPC marker.
func StripLocalWorkbenchHeader(r *http.Request) {
	r.Header.Del(gatewayipc.LocalWorkbenchHeader)
	r.Trailer.Del(gatewayipc.LocalWorkbenchHeader)
}

type localWorkbenchContextKey struct{}

// IsLocalWorkbench reports whether dashboard auth authenticated a direct local workbench request.
func IsLocalWorkbench(r *http.Request) bool {
	trusted, _ := r.Context().Value(localWorkbenchContextKey{}).(bool)
	return trusted
}

// LocalWorkbenchPolicy checks the transport and browser origin of Pico WebSocket requests.
// The session cookie is checked separately by LauncherDashboardAuth.
func LocalWorkbenchPolicy(trustedProxyCIDRs []string) (func(*http.Request) bool, error) {
	trustedProxies, err := parseCIDRNets(trustedProxyCIDRs)
	if err != nil {
		return nil, err
	}
	return func(r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/pico/ws" ||
			r.URL.IsAbs() || r.URL.RawPath != "" || isForwardedWorkbenchRequest(r) {
			return false
		}

		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if err != nil || !peer.Addr().Unmap().IsLoopback() || containsIP(trustedProxies, peer.Addr().AsSlice()) ||
			!ok || local == nil || !local.IP.IsLoopback() {
			return false
		}

		scheme := "http"
		defaultPort := 80
		if r.TLS != nil {
			scheme, defaultPort = "https", 443
		}
		origin, err := url.Parse(scheme + "://" + r.Host)
		if err != nil || origin.Host != r.Host || origin.User != nil {
			return false
		}
		host := origin.Hostname()
		if !strings.EqualFold(host, "localhost") {
			addr, err := netip.ParseAddr(host)
			if err != nil || !addr.Unmap().IsLoopback() || !local.IP.Equal(addr.AsSlice()) {
				return false
			}
		}
		port := origin.Port()
		if (port == "" && local.Port != defaultPort) || (port != "" && port != strconv.Itoa(local.Port)) {
			return false
		}

		fetchSite := r.Header.Values("Sec-Fetch-Site")
		sameOriginFetch := len(fetchSite) == 1 && fetchSite[0] == "same-origin"
		if len(fetchSite) != 0 && !sameOriginFetch {
			return false
		}
		origins := r.Header.Values("Origin")
		return len(origins) == 1 && strings.EqualFold(origins[0], origin.String())
	}, nil
}

func isForwardedWorkbenchRequest(r *http.Request) bool {
	for name := range r.Header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-forwarded-") || strings.HasPrefix(lower, "x-original-") {
			return true
		}
		switch lower {
		case "forwarded",
			"via",
			"x-real-ip",
			"x-client-ip",
			"x-proxyuser-ip",
			"cf-connecting-ip",
			"cf-ray",
			"true-client-ip":
			return true
		}
	}
	return false
}
