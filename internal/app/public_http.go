package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
)

func publicDestinationIP(address netip.Addr) bool {
	address = address.Unmap()
	if address.Zone() != "" || !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() {
		return false
	}
	// Limit IPv6 to global unicast allocations, excluding translation prefixes.
	if address.Is6() && !netip.MustParsePrefix("2000::/3").Contains(address) {
		return false
	}
	for _, block := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		if netip.MustParsePrefix(block).Contains(address) {
			return false
		}
	}
	return true
}

var defaultPublicTransport = newPublicTransport(http.DefaultTransport.(*http.Transport))

func publicTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		return defaultPublicTransport
	}
	transport, ok := base.(*http.Transport)
	if !ok {
		// In-process fixture transports handle requests without dialing the destination.
		return base
	}
	return newPublicTransport(transport)
}

func newPublicTransport(transport *http.Transport) *http.Transport {
	t := transport.Clone()
	// A proxy or custom TLS dialer could resolve the hostname independently.
	t.Proxy = nil
	t.DialTLS = nil
	t.DialTLSContext = nil
	t.DialContext = dialPublic
	return t
}

// Validate every DNS answer and dial only the checked numeric addresses.
// The request hostname is still used for TLS certificate verification.
func dialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !publicDestinationIP(ip) {
			return nil, errors.New("Destination is not public")
		}
	}
	var last error
	for _, ip := range ips {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("Destination has no public address")
	}
	return nil, last
}
