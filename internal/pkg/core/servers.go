package core

import (
	"net"
	"strconv"

	"github.com/pkg/errors"
)

// validateServers checks that at least one ingress is enabled and that all enabled servers listen on different
// addresses.
func validateServers(cfg *KelonConfiguration) error {
	ingressHTTPEnabled := cfg.IngressHTTPEnabled != nil && *cfg.IngressHTTPEnabled
	ingressEnvoyEnabled := cfg.IngressEnvoyEnabled != nil && *cfg.IngressEnvoyEnabled
	if !ingressHTTPEnabled && !ingressEnvoyEnabled {
		return errors.Errorf("at least one ingress must be enabled, enable the HTTP or the Envoy ingress")
	}

	enabled := []namedAddr{{name: "management server", host: cfg.ManagementHost, port: cfg.ManagementPort}}
	if ingressHTTPEnabled {
		enabled = append(enabled, namedAddr{name: "HTTP ingress", host: cfg.IngressHTTPHost, port: cfg.IngressHTTPPort})
	}
	if ingressEnvoyEnabled {
		enabled = append(enabled, namedAddr{name: "Envoy ingress", host: cfg.IngressEnvoyHost, port: cfg.IngressEnvoyPort})
	}
	return validateAddresses(enabled)
}

type namedAddr struct {
	name string
	host *string
	port *uint16
}

// validateAddresses checks that every server has a port and listens on an address, which no other server uses.
func validateAddresses(servers []namedAddr) error {
	// Server names, mapped by address
	used := map[string]string{}
	for _, server := range servers {
		if server.port == nil || *server.port == 0 {
			return errors.Errorf("port of the %s must be set", server.name)
		}
		addr := joinHostPort(server.host, server.port)
		if other, ok := used[addr]; ok {
			return errors.Errorf("the %s and the %s must listen on different addresses, both use %q", other, server.name, addr)
		}
		used[addr] = server.name
	}
	return nil
}

// joinHostPort joins host and port to an address ([host]:port). An empty host listens on all interfaces.
func joinHostPort(host *string, port *uint16) string {
	h := ""
	if host != nil {
		h = *host
	}
	p := uint16(0)
	if port != nil {
		p = *port
	}
	return net.JoinHostPort(h, strconv.Itoa(int(p)))
}
