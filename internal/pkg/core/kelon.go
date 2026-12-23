package core

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/internal/pkg/builtins"
	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/data"
	"github.com/unbasical/kelon/internal/pkg/opa"
	"github.com/unbasical/kelon/internal/pkg/request"
	"github.com/unbasical/kelon/internal/pkg/server"
	"github.com/unbasical/kelon/internal/pkg/server/ingress"
	"github.com/unbasical/kelon/internal/pkg/server/management"
	"github.com/unbasical/kelon/internal/pkg/telemetry"
	"github.com/unbasical/kelon/internal/pkg/translate"
	"github.com/unbasical/kelon/internal/pkg/watcher"
)

type KelonConfiguration struct {
	// Config paths
	ConfigPath        *string
	ConfigWatcherPath *string
	RegoDir           *string
	OperandDir        *string

	// Additional config
	PathPrefix     *string
	AstSkipUnknown *bool

	// Logging
	AccessDecisionLogLevel *string

	// Configs for the servers. An empty host listens on all interfaces.
	// The management server serves health, metrics and OPA's Policy-API
	ManagementHost *string
	ManagementPort *uint16
	// IngressHTTPEnabled enables the HTTP ingress, which serves OPA's Data-API to decide on requests
	IngressHTTPEnabled *bool
	IngressHTTPHost    *string
	IngressHTTPPort    *uint16
	// IngressEnvoyEnabled enables the Envoy ingress, which serves Envoy's ext_authz gRPC API to decide on requests
	IngressEnvoyEnabled    *bool
	IngressEnvoyHost       *string
	IngressEnvoyPort       *uint16
	IngressEnvoyDryRun     *bool
	IngressEnvoyReflection *bool

	// Configs for telemetry
	MetricProvider           *string
	OtlpMetricExportProtocol *string
	OtlpMetricExportEndpoint *string
	TraceProvider            *string
	OtlpTraceExportProtocol  *string
	OtlpTraceExportEndpoint  *string
	OtlpServiceName          *string

	// Configs for validate mode
	Validate            bool
	InputBody           *string
	QueryOutputFilename *string
}

type Kelon struct {
	configured       bool
	logger           *log.Entry
	config           *KelonConfiguration
	dsLoggingWriter  io.Writer
	managementServer server.Server
	httpIngress      server.Server
	envoyIngress     server.Server
	configWatcher    watcher.ConfigWatcher
	metricsProvider  telemetry.MetricsProvider
	traceProvider    telemetry.TraceProvider
}

func (k *Kelon) Configure(config *KelonConfiguration) {
	if k.configured {
		return
	}

	k.logger = logging.LogForComponent("main")

	// Configure opa builtins
	builtins.RegisterLoggingFunctions()

	k.config = config

	k.configured = true
}

func (k *Kelon) Start() {
	if !k.configured {
		k.logger.Fatalf("Kelon was not configured! Please call Configure()!")
	}
	if err := validateServers(k.config); err != nil {
		k.logger.Fatalf("Invalid server configuration: %s", err)
	}

	// Init config loader
	configLoader := config.FileConfigLoader{
		FilePath: *k.config.ConfigPath,
	}

	// Start app after config is present
	k.makeConfigWatcher(configLoader, k.config.ConfigWatcherPath)
	k.configWatcher.Watch(k.onConfigLoaded)
	k.stopOnSIGTERM()
}

func (k *Kelon) onConfigLoaded(change watcher.ChangeType, loadedConf *config.ExternalConfig, err error) {
	if err != nil {
		k.logger.Fatalln("Unable to parse configuration: ", err.Error())
	}

	ctx := context.Background()

	if change == watcher.ChangeAll {
		// Configure application
		var (
			config     = new(config.AppConfig)
			compiler   = opa.NewPolicyCompiler()
			parser     = request.NewURLProcessor()
			mapper     = request.NewPathMapper()
			translator = translate.NewAstTranslator()
		)

		// Build config
		config.Global = loadedConf.Global
		config.APIMappings = loadedConf.APIMappings
		config.DatastoreSchemas = loadedConf.DatastoreSchemas
		config.Datastores = loadedConf.Datastores
		config.OPA = loadedConf.OPA
		config.MetricsProvider = k.makeTelemetryMetricsProvider(ctx)
		k.metricsProvider = config.MetricsProvider // Stopped gracefully later on
		config.TraceProvider = k.makeTelemetryTraceProvider(ctx)
		k.traceProvider = config.TraceProvider // Stopped gracefully later on

		serverConf := k.makeServerConfig(compiler, parser, mapper, translator, loadedConf)

		// load call operands for the datastore translator
		k.loadCallOperands(config)

		// Start the management server before the ingresses
		k.managementServer = k.startServer(ctx, management.NewServer(*k.config.PathPrefix, joinHostPort(k.config.ManagementHost, k.config.ManagementPort)), config, &serverConf)

		if *k.config.IngressHTTPEnabled {
			k.httpIngress = k.startServer(ctx, ingress.NewHTTPIngress(*k.config.PathPrefix, joinHostPort(k.config.IngressHTTPHost, k.config.IngressHTTPPort)), config, &serverConf)
		}

		if *k.config.IngressEnvoyEnabled {
			k.envoyIngress = k.startServer(ctx, ingress.NewEnvoyIngress(ingress.EnvoyConfig{
				Addr:                   joinHostPort(k.config.IngressEnvoyHost, k.config.IngressEnvoyPort),
				DryRun:                 *k.config.IngressEnvoyDryRun,
				EnableReflection:       *k.config.IngressEnvoyReflection,
				AccessDecisionLogLevel: *k.config.AccessDecisionLogLevel,
			}), config, &serverConf)
		}
	}
}

func (k *Kelon) makeTelemetryMetricsProvider(ctx context.Context) telemetry.MetricsProvider {
	if k.config.MetricProvider != nil && *k.config.MetricProvider != "" {
		provider, err := telemetry.NewMetricsProvider(ctx, *k.config.OtlpServiceName, *k.config.MetricProvider, *k.config.OtlpMetricExportProtocol, *k.config.OtlpMetricExportEndpoint)
		if err != nil {
			k.logger.Fatalf("Error during creation of MetricsProvider %q: %s", *k.config.MetricProvider, err)
		}

		if err := provider.Configure(ctx); err != nil {
			k.logger.Fatalf("Error during configuration of MetricsProvider %q: %s", *k.config.MetricProvider, err.Error())
		}

		return provider
	}
	return telemetry.NewNoopMetricProvider()
}

func (k *Kelon) makeTelemetryTraceProvider(ctx context.Context) telemetry.TraceProvider {
	if k.config.TraceProvider != nil && *k.config.TraceProvider != "" {
		provider, err := telemetry.NewTraceProvider(ctx, *k.config.OtlpServiceName, *k.config.OtlpTraceExportProtocol, *k.config.OtlpTraceExportEndpoint)
		if err != nil {
			k.logger.Fatalf("Error during creation of TraceProvider %q: %s", *k.config.TraceProvider, err)
		}

		if err := provider.Configure(ctx); err != nil {
			k.logger.Fatalf("Error during configuration of TraceProvider %q: %s", *k.config.TraceProvider, err.Error())
		}

		return provider
	}
	return telemetry.NewNoopTraceProvider()
}

func (k *Kelon) makeConfigWatcher(configLoader config.FileConfigLoader, configWatcherPath *string) {
	if k.config.RegoDir == nil || *k.config.RegoDir == "" {
		k.configWatcher = watcher.NewSimple(configLoader)
	} else {
		// Set configWatcherPath to rego path by default
		if configWatcherPath == nil || *configWatcherPath == "" {
			configWatcherPath = k.config.RegoDir
		}
		k.configWatcher = watcher.NewFileWatcher(configLoader, *configWatcherPath)
	}
}

func (k *Kelon) loadCallOperands(appConfig *config.AppConfig) {
	ops, err := data.LoadAllCallOperands(appConfig.Datastores, k.config.OperandDir)
	if err != nil {
		k.logger.Fatalln(err.Error())
	}
	appConfig.CallOperands = ops
}

// startServer configures and starts srv
func (k *Kelon) startServer(ctx context.Context, srv server.Server, appConfig *config.AppConfig, serverConf *server.Config) server.Server {
	if err := srv.Configure(ctx, appConfig, serverConf); err != nil {
		k.logger.Fatalln(err.Error())
	}
	if err := srv.Start(); err != nil {
		k.logger.Fatalln(err.Error())
	}
	return srv
}

func (k *Kelon) makeServerConfig(compiler opa.PolicyCompiler, parser request.PathProcessor, mapper request.PathMapper, translator translate.AstTranslator, loadedConf *config.ExternalConfig) server.Config {
	// Build server config
	serverConf := server.Config{
		Compiler: &compiler,
		PolicyCompilerConfig: opa.PolicyCompilerConfig{
			Prefix:        k.config.PathPrefix,
			RegoDir:       k.config.RegoDir,
			OPAConfig:     loadedConf.OPA,
			ConfigWatcher: &k.configWatcher,
			PathProcessor: &parser,
			PathProcessorConfig: request.PathProcessorConfig{
				PathMapper: &mapper,
			},
			Translator: &translator,
			AstTranslatorConfig: translate.AstTranslatorConfig{
				Datastores:   data.MakeDatastores(loadedConf, k.dsLoggingWriter, k.config.Validate),
				SkipUnknown:  *k.config.AstSkipUnknown,
				ValidateMode: k.config.Validate,
			},
			AccessDecisionLogLevel: strings.ToUpper(*k.config.AccessDecisionLogLevel),
		},
	}
	return serverConf
}

func parseBodyFromString(input string) (map[string]any, error) {
	in := []byte(input)
	var raw map[string]any

	err := json.Unmarshal(in, &raw)
	return raw, err
}

func (k *Kelon) stopOnSIGTERM() {
	interruptChan := make(chan os.Signal, 1)
	signal.Notify(interruptChan, os.Interrupt, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2)

	// Block until we receive our signal.
	<-interruptChan

	k.logger.Infoln("Caught SIGTERM...")

	// Stop metrics provider
	// This is done blocking to ensure all metrics are sent!
	k.metricsProvider.Shutdown(context.Background())

	// Stop trace provider
	// This is done blocking to ensure all traces are sent!
	k.traceProvider.Shutdown(context.Background())

	// Stop the ingresses before the management server
	for _, srv := range []server.Server{k.envoyIngress, k.httpIngress, k.managementServer} {
		if srv == nil {
			continue
		}
		if err := srv.Stop(time.Second * 10); err != nil {
			k.logger.Warnln(err.Error())
		}
	}
	// Give components enough time for graceful shutdown
	time.Sleep(5 * time.Second)
}
