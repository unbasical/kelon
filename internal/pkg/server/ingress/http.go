// Package ingress contains the ingresses, which decide on incoming requests with the opa.PolicyCompiler: the HTTP
// ingress providing OPA's Data-API and the Envoy ingress providing Envoy's ext_authz gRPC API.
package ingress

import (
	"context"
	"net/http"
	"time"

	"github.com/pkg/errors"
	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/constants"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/server"
)

type httpIngress struct {
	pathPrefix string
	addr       string
	configured bool
	appConf    *config.AppConfig
	config     *server.Config
	server     *server.HTTPServer
}

// NewHTTPIngress instantiates a server.Server, which provides OPA's Data-API ({pathPrefix}/data via GET and POST)
// on addr ([host]:port) to decide on requests.
func NewHTTPIngress(pathPrefix, addr string) server.Server {
	return &httpIngress{
		pathPrefix: pathPrefix,
		addr:       addr,
	}
}

// Configure - see server.Server
func (i *httpIngress) Configure(_ context.Context, appConf *config.AppConfig, serverConf *server.Config) error {
	// Exit if already configured
	if i.configured {
		return nil
	}

	// Configure subcomponents
	if serverConf.Compiler == nil {
		return errors.Errorf("HTTPIngress: Compiler not configured! ")
	}
	compiler := *serverConf.Compiler
	if err := compiler.Configure(appConf, &serverConf.PolicyCompilerConfig); err != nil {
		return err
	}

	// Assign variables
	i.appConf = appConf
	i.config = serverConf
	i.configured = true
	logging.LogForComponent("httpIngress").Infoln("Configured")
	return nil
}

// Start - see server.Server
func (i *httpIngress) Start() error {
	if !i.configured {
		return errors.Errorf("HTTPIngress was not configured! Please call Configure(). ")
	}
	if err := server.ValidatePathPrefix(i.pathPrefix); err != nil {
		return errors.Wrap(err, "HTTPIngress")
	}

	i.server = server.NewHTTPServer("httpIngress", i.addr, i.router(context.Background()))
	return i.server.Start()
}

func (i *httpIngress) router(ctx context.Context) *http.ServeMux {
	dataPath := server.Path(i.pathPrefix, constants.EndpointData)
	handle := func(handler http.HandlerFunc) http.Handler {
		return server.Instrument(ctx, i.inputHeaderMappingMiddleware(handler), constants.EndpointData, i.appConf.MetricsProvider, i.appConf.TraceProvider)
	}

	router := http.NewServeMux()
	router.Handle(http.MethodGet+" "+dataPath, handle(i.handleV1DataGet))
	router.Handle(http.MethodPost+" "+dataPath, handle(i.handleV1DataPost))
	router.Handle(dataPath, server.MethodNotAllowed(http.MethodGet, http.MethodPost))
	return router
}

// Stop - see server.Server
func (i *httpIngress) Stop(deadline time.Duration) error {
	if i.server == nil {
		return errors.Errorf("HTTPIngress has not been started yet")
	}
	return i.server.Stop(deadline)
}
