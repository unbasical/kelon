package ingress

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	extauthz "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/constants"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/opa"
	"github.com/unbasical/kelon/internal/pkg/server"
	"google.golang.org/genproto/googleapis/rpc/code"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"
)

// EnvoyConfig represents the configuration of the Envoy ingress.
type EnvoyConfig struct {
	// Addr the gRPC server listens on ([host]:port)
	Addr                   string `json:"addr"`
	DryRun                 bool   `json:"dry-run"`
	EnableReflection       bool   `json:"enable-reflection"`
	AccessDecisionLogLevel string
}

type envoyExtAuthzGrpcServer struct {
	cfg                 EnvoyConfig
	appConf             *config.AppConfig
	server              *grpc.Server
	compiler            *opa.PolicyCompiler
	preparedQueryDoOnce *sync.Once
}

type envoyIngress struct {
	configured bool
	appConf    *config.AppConfig
	config     *server.Config
	envoy      *envoyExtAuthzGrpcServer
}

// NewEnvoyIngress instantiates a server.Server, which provides Envoy's ext_authz gRPC API to decide on requests.
func NewEnvoyIngress(config EnvoyConfig) server.Server {
	return &envoyIngress{
		configured: false,
		appConf:    nil,
		config:     nil,
		envoy: &envoyExtAuthzGrpcServer{
			cfg:                 config,
			appConf:             nil,
			server:              nil,
			compiler:            nil,
			preparedQueryDoOnce: nil,
		},
	}
}

// Configure - see server.Server
func (i *envoyIngress) Configure(_ context.Context, appConf *config.AppConfig, serverConf *server.Config) error {
	// Exit if already configured
	if i.configured {
		return nil
	}

	// Configure subcomponents
	if serverConf.Compiler == nil {
		return errors.Errorf("EnvoyIngress: Compiler not configured! ")
	}
	compiler := *serverConf.Compiler
	if err := compiler.Configure(appConf, &serverConf.PolicyCompilerConfig); err != nil {
		return err
	}

	// Assign variables
	i.envoy.compiler = &compiler
	i.appConf = appConf
	i.config = serverConf
	i.configured = true
	i.envoy.appConf = appConf
	logging.LogForComponent("envoyIngress").Infoln("Configured")
	return nil
}

// Start - see server.Server
func (i *envoyIngress) Start() error {
	if !i.configured {
		return errors.Errorf("EnvoyIngress was not configured! Please call Configure(). ")
	}

	// Init grpc server
	options := i.makeServerInterceptor()
	i.envoy.server = grpc.NewServer(options...)
	// Register Authorization Server
	extauthz.RegisterAuthorizationServer(i.envoy.server, i.envoy)

	// Register reflection service on gRPC server
	if i.envoy.cfg.EnableReflection {
		reflection.Register(i.envoy.server)
	}

	logging.LogForComponent("envoyIngress").Infof("Starting envoy grpc-server at: %s", i.envoy.cfg.Addr)
	return i.envoy.Start(context.Background())
}

// Stop - see server.Server
func (i *envoyIngress) Stop(deadline time.Duration) error {
	if i.envoy.server == nil {
		return errors.Errorf("EnvoyIngress has not bin started yet")
	}

	logging.LogForComponent("envoyIngress").Infof("Stopping envoy grpc-server at: %s", i.envoy.cfg.Addr)
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()

	i.envoy.Stop(ctx)
	return nil
}

// Start the underlying grpc-server. Returns an error if it is unable to listen, i.e. because the address is in use.
func (p *envoyExtAuthzGrpcServer) Start(_ context.Context) error {
	l, err := net.Listen("tcp", p.cfg.Addr)
	if err != nil {
		return errors.Wrapf(err, "EnvoyIngress: Unable to listen on %s", p.cfg.Addr)
	}
	go p.serve(l)
	return nil
}

// Stop the underlying grpc-server
func (p *envoyExtAuthzGrpcServer) Stop(_ context.Context) {
	p.server.Stop()
}

// Reconfigure the underlying grpc-server (Unused! Just to conform with the interface)
func (p *envoyExtAuthzGrpcServer) Reconfigure(_ context.Context, _ any) {
}

func (p *envoyExtAuthzGrpcServer) serve(l net.Listener) {
	log.WithFields(log.Fields{
		"address":              l.Addr().String(),
		"dry-run":              p.cfg.DryRun,
		"enable-reflection":    p.cfg.EnableReflection,
		logging.LabelComponent: "envoyExtAuthzGrpcServer",
	}).Info("Starting gRPC server.")

	// The listener is closed automatically by Serve when it returns.
	if err := p.server.Serve(l); err != nil {
		logging.LogForComponent("envoyExtAuthzGrpcServer").WithError(err).Fatal("Listener failed.")
	}

	logging.LogForComponent("envoyExtAuthzGrpcServer").Info("Listener exited.")
}

// Check a new incoming request
func (p *envoyExtAuthzGrpcServer) Check(ctx context.Context, req *extauthz.CheckRequest) (*extauthz.CheckResponse, error) {
	// Rebuild http request
	r := req.GetAttributes().GetRequest().GetHttp()
	path := r.GetPath()
	if r.Query != "" {
		path = fmt.Sprintf("%s?%s", path, r.GetQuery())
	}
	body := r.GetBody()
	if body == "" {
		body = "{}"
	}

	token := ""
	if tokenHeader, ok := r.GetHeaders()["authorization"]; ok {
		token = tokenHeader
	}

	inputBody := make(map[string]any)
	inputBody["method"] = r.GetMethod()
	inputBody["path"] = path
	inputBody["token"] = token
	inputBody["payload"] = body

	decision, err := (*p.compiler).Execute(ctx, map[string]any{constants.Input: inputBody})
	if err != nil {
		ingressErr := errors.Wrap(err, "EnvoyIngress: Error during request compilation")
		return nil, ingressErr
	}

	resp := &extauthz.CheckResponse{}

	var reason string
	var logDecision string
	if decision.Allow {
		logDecision = "ALLOW"
		resp.Status = &rpcstatus.Status{Code: int32(code.Code_OK)}
	} else {
		logDecision = "DENY"
		if !decision.Verify {
			reason = "Unauthenticated"
			resp.Status = &rpcstatus.Status{Code: int32(code.Code_UNAUTHENTICATED)}
		} else {
			reason = "Unauthorized"
			resp.Status = &rpcstatus.Status{Code: int32(code.Code_PERMISSION_DENIED)}
		}
	}

	if log.IsLevelEnabled(log.DebugLevel) {
		logFields := log.Fields{
			"dry-run":             p.cfg.DryRun,
			logging.LabelDecision: logDecision,
		}

		if !decision.Allow {
			logFields[logging.LabelReason] = reason
		}

		logging.LogForComponent("envoyExtAuthzGrpcServer").
			WithFields(logFields).
			WithError(err).
			Debug("Returning policy decision.")
	}

	// If dry-run mode, override the status code to unconditionally allow the request
	// DecisionLogging should reflect what "would" have happened
	if p.cfg.DryRun {
		if resp.Status.Code != int32(code.Code_OK) {
			resp.Status = &rpcstatus.Status{Code: int32(code.Code_OK)}
			resp.HttpResponse = &extauthz.CheckResponse_OkResponse{
				OkResponse: &extauthz.OkHttpResponse{},
			}
		}
	}

	return resp, nil
}

func (i *envoyIngress) makeServerInterceptor() []grpc.ServerOption {
	var options []grpc.ServerOption

	if i.appConf.MetricsProvider != nil {
		options = append(options, grpc.StatsHandler(i.appConf.MetricsProvider.GetGrpcInstrumentationHandler()))
	}

	if i.appConf.TraceProvider != nil {
		options = append(options, grpc.StatsHandler(i.appConf.TraceProvider.GetGrpcInstrumentationHandler()))
	}

	return options
}
