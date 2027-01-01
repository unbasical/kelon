package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/open-policy-agent/opa/v1/plugins"
	"github.com/pkg/errors"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/api"
	"github.com/unbasical/kelon/pkg/constants"
	"github.com/unbasical/kelon/pkg/constants/logging"
	"github.com/unbasical/kelon/pkg/opa"
)

type restProxy struct {
	pathPrefix string
	port       uint32
	configured bool
	appConf    *configs.AppConfig
	config     *api.ClientProxyConfig
	router     *http.ServeMux
	server     *http.Server

	metricsHandler http.Handler
	engine         *plugins.Manager
}

// Implements api.ClientProxy by providing OPA's Data-REST-API.
func NewRestProxy(pathPrefix string, port uint32) api.ClientProxy {
	return &restProxy{
		pathPrefix: pathPrefix,
		port:       port,
		configured: false,
		appConf:    nil,
		config:     nil,
		router:     http.NewServeMux(),
	}
}

// See Configure() of api.ClientProxy
func (proxy *restProxy) Configure(_ context.Context, appConf *configs.AppConfig, serverConf *api.ClientProxyConfig) error {
	// Exit if already configured
	if proxy.configured {
		return nil
	}

	// Configure subcomponents
	if serverConf.Compiler == nil {
		return errors.Errorf("RestProxy: Compiler not configured! ")
	}
	compiler := *serverConf.Compiler
	if err := compiler.Configure(appConf, &serverConf.PolicyCompilerConfig); err != nil {
		return err
	}

	provider, ok := compiler.(opa.EngineProvider)
	if !ok {
		return errors.New("REST requires policy administration")
	}
	proxy.engine = provider.GetEngine()
	// Configure telemetry (if set)
	if appConf.MetricsProvider != nil {
		if metricsHandler, handlerErr := appConf.MetricsProvider.GetHTTPMetricsHandler(); handlerErr == nil {
			proxy.metricsHandler = metricsHandler
		}
	}

	// Assign variables
	proxy.appConf = appConf
	proxy.config = serverConf
	proxy.configured = true
	logging.LogForComponent("restProxy").Infoln("Configured RestProxy")
	return nil
}

// See Start() of api.ClientProxy
func (proxy *restProxy) Start() error {
	if !proxy.configured {
		err := errors.Errorf("RestProxy was not configured! Please call Configure(). ")
		return err
	}

	if err := proxy.registerRoutes(context.Background()); err != nil {
		return err
	}

	proxy.server = &http.Server{
		Handler:           proxy.router,
		Addr:              fmt.Sprintf(":%d", proxy.port),
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		ReadHeaderTimeout: 0,
	}

	listener, err := net.Listen("tcp", proxy.server.Addr)
	if err != nil {
		return err
	}
	go func() {
		if err := proxy.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.LogForComponent("restProxy").WithError(err).Error("HTTP server stopped")
		}
	}()
	return nil
}

// registerRoutes registers all endpoints below the path prefix at the router.
func (proxy *restProxy) registerRoutes(ctx context.Context) error {
	if err := validatePathPrefix(proxy.pathPrefix); err != nil {
		return errors.Wrap(err, "RestProxy")
	}

	endpointDataWithParams := fmt.Sprintf("%s/{%s...}", constants.EndpointData, constants.URLParamID)
	endpointPoliciesWithParams := fmt.Sprintf("%s/{%s...}", constants.EndpointPolicies, constants.URLParamID)
	handle := func(method, path, endpoint string, handler http.HandlerFunc, options ...middlewareOption) {
		pattern := fmt.Sprintf("%s %s%s", method, strings.TrimRight(proxy.pathPrefix, "/"), path)
		proxy.router.Handle(pattern, proxy.applyHandlerMiddleware(ctx, endpoint, handler, options...))
	}

	// Endpoints to validate queries
	handle(http.MethodGet, constants.EndpointData, constants.EndpointData, proxy.handleV1DataGet, withHeaderExtraction(true))
	handle(http.MethodPost, constants.EndpointData, constants.EndpointData, proxy.handleV1DataPost, withHeaderExtraction(true))

	if proxy.config.LocalWrites {
		// Endpoints to update data
		handle(http.MethodPut, endpointDataWithParams, constants.EndpointData, requireID(proxy.handleV1DataPut))
		handle(http.MethodPatch, endpointDataWithParams, constants.EndpointData, requireID(proxy.handleV1DataPatch))
		handle(http.MethodDelete, endpointDataWithParams, constants.EndpointData, requireID(proxy.handleV1DataDelete))
		handle(http.MethodPut, endpointPoliciesWithParams, constants.EndpointPolicies, requireID(proxy.handleV1PolicyPut))
		handle(http.MethodDelete, endpointPoliciesWithParams, constants.EndpointPolicies, requireID(proxy.handleV1PolicyDelete))
	}
	handle(http.MethodGet, constants.EndpointPolicies, constants.EndpointPolicies, proxy.handleV1PolicyGetList)
	handle(http.MethodGet, endpointPoliciesWithParams, constants.EndpointPolicies, requireID(proxy.handleV1PolicyGet))
	// Without these, ServeMux would redirect other methods on the collection to its {id...} route
	proxy.router.Handle(strings.TrimRight(proxy.pathPrefix, "/")+constants.EndpointData, methodNotAllowed(http.MethodGet, http.MethodPost))
	proxy.router.Handle(strings.TrimRight(proxy.pathPrefix, "/")+constants.EndpointPolicies, methodNotAllowed(http.MethodGet))

	// Endpoint for monitoring
	if proxy.metricsHandler != nil {
		logging.LogForComponent("restProxy").Infof("Registered %s endpoint", constants.EndpointMetrics)
		proxy.router.Handle(constants.EndpointMetrics, proxy.metricsHandler)
	}
	proxy.router.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if proxy.config.Ready == nil || proxy.config.Ready(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	proxy.router.HandleFunc(http.MethodGet+" "+constants.EndpointHealth, func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("{\"status\": \"healthy\"}"))
	})
	return nil
}

// validatePathPrefix checks that the path prefix can be part of the router's patterns, which panics on invalid ones.
func validatePathPrefix(pathPrefix string) error {
	if pathPrefix != "" && !strings.HasPrefix(pathPrefix, "/") {
		return errors.Errorf("path prefix must start with '/', got %q", pathPrefix)
	}
	if strings.ContainsAny(pathPrefix, "{} \t\n") {
		return errors.Errorf("path prefix must not contain whitespace, '{' or '}', got %q", pathPrefix)
	}
	return nil
}

// methodNotAllowed responds with 405 and the allowed methods.
func methodNotAllowed(allowed ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

// requireID responds with 404 if the request's path ends with a slash instead of an ID, because the {id...} wildcard
// also matches an empty ID.
func requireID(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue(constants.URLParamID) == "" {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}
}

// See Stop() of api.ClientProxy
func (proxy *restProxy) Stop(deadline time.Duration) error {
	if proxy.server == nil {
		return errors.Errorf("RestProxy has not bin started yet")
	}

	logging.LogForComponent("restProxy").Infof("Stopping server at: http://localhost:%d%s", proxy.port, proxy.pathPrefix)

	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	if err := proxy.server.Shutdown(ctx); err != nil {
		_ = proxy.server.Close()
		return err
	}
	return nil
}
