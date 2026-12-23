// Package server contains the servers of kelon, which handle incoming requests: the ingresses in package ingress,
// which decide on requests with the opa.PolicyCompiler, and the management server in package management, which
// manages the policy engine and exposes health and metrics.
package server

import (
	"context"
	"time"

	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/opa"
)

// Config contains all configuration needed by a single server.Server to run.
//
// Note that this configuration also contains all configurations for nested components. With this in mind, an
// instance of a Server can be seen as a standalone thread with all its subcomponents attached to it.
// As a result of that, two servers that handle different types of requests (i.e. gRPC and HTTP) should be able
// to run in parallel.
type Config struct {
	Compiler *opa.PolicyCompiler
	opa.PolicyCompilerConfig
}

// Server is the interface of kelon's servers: the ingresses, which serve as the external interface of kelon and
// delegate client requests to the opa.PolicyCompiler, and the management server.
//
// Note that this component also has access to all sub-components. With this in mind, an
// instance of a Server can be seen as a standalone thread with all its subcomponents attached to it.
// As a result of that, two servers that handle different types of requests (i.e. gRPC and HTTP) should be able
// to run in parallel.
type Server interface {

	// Configure() first triggers the Configure method of all sub-components and afterwards configures the Server itself.
	// Please note that Configure has to be called once before the component can be used (Otherwise Start() will return an error)!
	//
	// If any sub-component or the Server itself fails during this process, the encountered error will be returned (otherwise nil).
	Configure(ctx context.Context, appConf *config.AppConfig, serverConf *Config) error

	// Start() will make the previous configured Server handle incoming requests.
	//
	// This process should be implemented in a non-blocking manner!
	// If the Server was not configured before, or any error occurred during startup, an error will be returned (otherwise nil).
	Start() error

	// Stop() will make the Server to shutdown gracefully.
	//
	// This process should be implemented in a non-blocking manner!
	// If the Server was not started before, or any error occurred during shutdown, an error will be returned (otherwise nil).
	Stop(deadline time.Duration) error
}
