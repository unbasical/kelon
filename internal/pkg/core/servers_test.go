package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func validServerConfig() *KelonConfiguration {
	return &KelonConfiguration{
		ManagementHost:      new(""),
		ManagementPort:      new(uint16(8182)),
		IngressHTTPEnabled:  new(true),
		IngressHTTPHost:     new(""),
		IngressHTTPPort:     new(uint16(8181)),
		IngressEnvoyEnabled: new(false),
		IngressEnvoyHost:    new(""),
		IngressEnvoyPort:    new(uint16(9191)),
	}
}

func TestValidateServers(t *testing.T) {
	tests := []struct {
		name    string
		modify  func(cfg *KelonConfiguration)
		wantErr string
	}{
		{name: "HTTP ingress only", modify: func(*KelonConfiguration) {}},
		{name: "HTTP and Envoy ingress", modify: func(cfg *KelonConfiguration) { cfg.IngressEnvoyEnabled = new(true) }},
		{name: "Envoy ingress only", modify: func(cfg *KelonConfiguration) {
			cfg.IngressHTTPEnabled = new(false)
			cfg.IngressEnvoyEnabled = new(true)
		}},
		{name: "disabled server may share address", modify: func(cfg *KelonConfiguration) {
			cfg.IngressHTTPEnabled = new(false)
			cfg.IngressEnvoyEnabled = new(true)
			cfg.IngressHTTPPort = cfg.ManagementPort
		}},
		{name: "same port on different hosts", modify: func(cfg *KelonConfiguration) {
			cfg.ManagementHost = new("127.0.0.1")
			cfg.IngressHTTPHost = new("10.0.0.1")
			cfg.IngressHTTPPort = cfg.ManagementPort
		}},
		{name: "no ingress enabled", modify: func(cfg *KelonConfiguration) { cfg.IngressHTTPEnabled = new(false) }, wantErr: "at least one ingress must be enabled, enable the HTTP or the Envoy ingress"},
		{name: "missing management port", modify: func(cfg *KelonConfiguration) { cfg.ManagementPort = new(uint16(0)) }, wantErr: "port of the management server must be set"},
		{name: "missing port of enabled server", modify: func(cfg *KelonConfiguration) {
			cfg.IngressEnvoyEnabled = new(true)
			cfg.IngressEnvoyPort = nil
		}, wantErr: "port of the Envoy ingress must be set"},
		{name: "HTTP ingress and management server share address", modify: func(cfg *KelonConfiguration) { cfg.IngressHTTPPort = cfg.ManagementPort }, wantErr: `the management server and the HTTP ingress must listen on different addresses, both use ":8182"`},
		{name: "HTTP and Envoy ingress share address", modify: func(cfg *KelonConfiguration) {
			cfg.IngressEnvoyEnabled = new(true)
			cfg.IngressHTTPHost = new("127.0.0.1")
			cfg.IngressEnvoyHost = new("127.0.0.1")
			cfg.IngressEnvoyPort = cfg.IngressHTTPPort
		}, wantErr: `the HTTP ingress and the Envoy ingress must listen on different addresses, both use "127.0.0.1:8181"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validServerConfig()
			tt.modify(cfg)

			err := validateServers(cfg)

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tt.wantErr)
		})
	}
}

func TestJoinHostPort(t *testing.T) {
	assert.Equal(t, ":8181", joinHostPort(new(""), new(uint16(8181))))
	assert.Equal(t, ":8181", joinHostPort(nil, new(uint16(8181))))
	assert.Equal(t, "127.0.0.1:8182", joinHostPort(new("127.0.0.1"), new(uint16(8182))))
	assert.Equal(t, "[::1]:9191", joinHostPort(new("::1"), new(uint16(9191))))
}
