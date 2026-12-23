// Package management contains the server, which manages the policy engine via OPA's Policy- and Data-API and exposes
// kelon's health and metrics.
package management

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/pkg/errors"
	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/constants"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/server"
)

type managementServer struct {
	pathPrefix     string
	addr           string
	configured     bool
	appConf        *config.AppConfig
	config         *server.Config
	server         *server.HTTPServer
	metricsHandler http.Handler
}

// NewServer instantiates a server.Server, which serves on addr ([host]:port)
//   - /health for liveness probes
//   - /metrics, if a metrics provider with an HTTP handler is configured
//   - OPA's Policy-API ({pathPrefix}/policies) to manage the policies of the policy engine
//   - OPA's Data-API ({pathPrefix}/data/{path} via PUT, PATCH and DELETE) to manage the data of the policy engine
func NewServer(pathPrefix, addr string) server.Server {
	return &managementServer{
		pathPrefix: pathPrefix,
		addr:       addr,
	}
}

// Configure - see server.Server
func (s *managementServer) Configure(_ context.Context, appConf *config.AppConfig, serverConf *server.Config) error {
	// Exit if already configured
	if s.configured {
		return nil
	}

	// Configure subcomponents, the policy engine is part of the compiler
	if serverConf.Compiler == nil {
		return errors.Errorf("ManagementServer: Compiler not configured! ")
	}
	compiler := *serverConf.Compiler
	if err := compiler.Configure(appConf, &serverConf.PolicyCompilerConfig); err != nil {
		return err
	}

	// Configure telemetry (if set)
	if appConf.MetricsProvider != nil {
		if metricsHandler, handlerErr := appConf.MetricsProvider.GetHTTPMetricsHandler(); handlerErr == nil {
			s.metricsHandler = metricsHandler
		}
	}

	// Assign variables
	s.appConf = appConf
	s.config = serverConf
	s.configured = true
	logging.LogForComponent("managementServer").Infoln("Configured")
	return nil
}

// Start - see server.Server
func (s *managementServer) Start() error {
	if !s.configured {
		return errors.Errorf("ManagementServer was not configured! Please call Configure(). ")
	}
	if err := server.ValidatePathPrefix(s.pathPrefix); err != nil {
		return errors.Wrap(err, "ManagementServer")
	}

	s.server = server.NewHTTPServer("managementServer", s.addr, s.router(context.Background()))
	return s.server.Start()
}

func (s *managementServer) router(ctx context.Context) *http.ServeMux {
	endpointDataWithParams := fmt.Sprintf("%s/{%s...}", constants.EndpointData, constants.URLParamID)
	endpointPoliciesWithParams := fmt.Sprintf("%s/{%s...}", constants.EndpointPolicies, constants.URLParamID)

	router := http.NewServeMux()
	handle := func(method, path, endpoint string, handler http.HandlerFunc) {
		router.Handle(method+" "+server.Path(s.pathPrefix, path), server.Instrument(ctx, handler, endpoint, s.appConf.MetricsProvider, s.appConf.TraceProvider))
	}

	// Endpoints to update data
	handle(http.MethodPut, endpointDataWithParams, constants.EndpointData, server.RequireID(s.handleV1DataPut))
	handle(http.MethodPatch, endpointDataWithParams, constants.EndpointData, server.RequireID(s.handleV1DataPatch))
	handle(http.MethodDelete, endpointDataWithParams, constants.EndpointData, server.RequireID(s.handleV1DataDelete))
	// Endpoints to update policies
	handle(http.MethodGet, constants.EndpointPolicies, constants.EndpointPolicies, s.handleV1PolicyGetList)
	handle(http.MethodGet, endpointPoliciesWithParams, constants.EndpointPolicies, server.RequireID(s.handleV1PolicyGet))
	handle(http.MethodPut, endpointPoliciesWithParams, constants.EndpointPolicies, server.RequireID(s.handleV1PolicyPut))
	handle(http.MethodDelete, endpointPoliciesWithParams, constants.EndpointPolicies, server.RequireID(s.handleV1PolicyDelete))
	// Without this, ServeMux would redirect other methods on the collection to its {id...} route
	router.Handle(server.Path(s.pathPrefix, constants.EndpointPolicies), server.MethodNotAllowed(http.MethodGet))

	// Endpoints for monitoring
	if s.metricsHandler != nil {
		logging.LogForComponent("managementServer").Infof("Registered %s endpoint", constants.EndpointMetrics)
		router.Handle(constants.EndpointMetrics, s.metricsHandler)
	}
	router.HandleFunc(http.MethodGet+" "+constants.EndpointHealth, func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("{\"status\": \"healthy\"}"))
	})
	return router
}

// Stop - see server.Server
func (s *managementServer) Stop(deadline time.Duration) error {
	if s.server == nil {
		return errors.Errorf("ManagementServer has not been started yet")
	}
	return s.server.Stop(deadline)
}
