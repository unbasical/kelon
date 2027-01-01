package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/configs"
	apiInt "github.com/unbasical/kelon/internal/pkg/api"
	"github.com/unbasical/kelon/internal/pkg/api/envoy"
	"github.com/unbasical/kelon/internal/pkg/builtins"
	"github.com/unbasical/kelon/internal/pkg/data"
	opaInt "github.com/unbasical/kelon/internal/pkg/opa"
	requestInt "github.com/unbasical/kelon/internal/pkg/request"
	translateInt "github.com/unbasical/kelon/internal/pkg/translate"
	watcherInt "github.com/unbasical/kelon/internal/pkg/watcher"
	"github.com/unbasical/kelon/pkg/api"
	"github.com/unbasical/kelon/pkg/constants/logging"
	"github.com/unbasical/kelon/pkg/opa"
	"github.com/unbasical/kelon/pkg/request"
	"github.com/unbasical/kelon/pkg/telemetry"
	"github.com/unbasical/kelon/pkg/translate"
)

type KelonConfiguration struct {
	// Config paths
	ConfigPath        *string
	ConfigWatcherPath *string
	RegoDir           *string
	OperandDir        *string

	// Additional config
	PathPrefix     *string
	Port           *uint32
	AstSkipUnknown *bool

	// Logging
	AccessDecisionLogLevel *string

	// Configs for envoy external auth
	EnvoyPort       *uint32
	EnvoyDryRun     *bool
	EnvoyReflection *bool

	// Configs for telemetry
	MetricProvider           *string
	OtlpMetricExportProtocol *string
	OtlpMetricExportEndpoint *string
	TraceProvider            *string
	OtlpTraceExportProtocol  *string
	OtlpTraceExportEndpoint  *string
	OtlpServiceName          *string

	// Configs for validate mode
	LocalWrites         bool
	Validate            bool
	InputBody           *string
	QueryOutputFilename *string
}

type Kelon struct {
	configured      bool
	logger          *log.Entry
	config          *KelonConfiguration
	dsLoggingWriter io.Writer
	proxy           api.ClientProxy
	envoyProxy      api.ClientProxy
	ready           atomic.Bool
	resources       []data.Managed
	stopEngine      func(context.Context)
	metricsProvider telemetry.MetricsProvider
	traceProvider   telemetry.TraceProvider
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

	// Init config loader
	configLoader := configs.FileConfigLoader{
		FilePath: *k.config.ConfigPath,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if path := k.config.ConfigWatcherPath; path != nil && *path != "" {
		watch, err := watcherInt.OnChange(ctx, *path, cancel)
		if err != nil {
			k.logger.Fatal(err)
		}
		defer func() { _ = watch.Close() }()
	}
	loadedConf, err := configLoader.Load()
	if err != nil {
		k.logger.Fatal(err)
	}
	k.serve(loadedConf)
	// Keep default signal handling during potentially long database retries.
	// Only a fully initialized process can receive traffic and needs draining.
	signals, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2)
	defer stop()
	k.ready.Store(signals.Err() == nil)
	<-signals.Done()
	k.shutdown()
}

func (k *Kelon) serve(loadedConf *configs.ExternalConfig) {
	ctx := context.Background()
	// Configure application
	var (
		config     = new(configs.AppConfig)
		compiler   = opaInt.NewPolicyCompiler()
		parser     = requestInt.NewURLProcessor()
		mapper     = requestInt.NewPathMapper()
		translator = translateInt.NewAstTranslator()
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

	// Start rest proxy
	k.resources = data.Resources(serverConf.Datastores)
	serverConf.Ready = k.checkReady
	serverConf.LocalWrites = k.config.LocalWrites
	k.startNewRestProxy(ctx, config, &serverConf)
	k.stopEngine = compiler.(opa.EngineProvider).GetEngine().Stop

	// Start envoyProxy proxy in addition to rest proxy as soon as a port was specified!
	if k.config.EnvoyPort != nil && *k.config.EnvoyPort != 0 {
		k.startNewEnvoyProxy(ctx, config, &serverConf)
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

func (k *Kelon) loadCallOperands(appConfig *configs.AppConfig) {
	ops, err := data.LoadAllCallOperands(appConfig.Datastores, k.config.OperandDir)
	if err != nil {
		k.logger.Fatalln(err.Error())
	}
	appConfig.CallOperands = ops
}

func (k *Kelon) startNewRestProxy(ctx context.Context, appConfig *configs.AppConfig, serverConf *api.ClientProxyConfig) {
	// Create Rest proxy and start
	k.proxy = apiInt.NewRestProxy(*k.config.PathPrefix, *k.config.Port)
	if err := k.proxy.Configure(ctx, appConfig, serverConf); err != nil {
		k.logger.Fatalln(err.Error())
	}
	// Start proxy
	if err := k.proxy.Start(); err != nil {
		k.logger.Fatalln(err.Error())
	}
}

func (k *Kelon) startNewEnvoyProxy(ctx context.Context, appConfig *configs.AppConfig, serverConf *api.ClientProxyConfig) {
	if *k.config.EnvoyPort == *k.config.Port {
		k.logger.Panic("Cannot start envoyProxy proxy and rest proxy on same port!")
	}

	// Create Rest proxy and start
	k.envoyProxy = envoy.NewEnvoyProxy(envoy.Config{
		Port:                   *k.config.EnvoyPort,
		DryRun:                 *k.config.EnvoyDryRun,
		EnableReflection:       *k.config.EnvoyReflection,
		AccessDecisionLogLevel: *k.config.AccessDecisionLogLevel,
	})
	if err := k.envoyProxy.Configure(ctx, appConfig, serverConf); err != nil {
		k.logger.Fatalln(err.Error())
	}
	// Start proxy
	if err := k.envoyProxy.Start(); err != nil {
		k.logger.Fatalln(err.Error())
	}
}

func (k *Kelon) makeServerConfig(compiler opa.PolicyCompiler, parser request.PathProcessor, mapper request.PathMapper, translator translate.AstTranslator, loadedConf *configs.ExternalConfig) api.ClientProxyConfig {
	// Build server config
	serverConf := api.ClientProxyConfig{
		Compiler: &compiler,
		PolicyCompilerConfig: opa.PolicyCompilerConfig{
			Prefix:    k.config.PathPrefix,
			RegoDir:   k.config.RegoDir,
			OPAConfig: loadedConf.OPA,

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

func (k *Kelon) checkReady(ctx context.Context) error {
	if !k.ready.Load() {
		return errors.New("starting or draining")
	}
	for _, resource := range k.resources {
		if err := resource.Ready(ctx); err != nil {
			return err
		}
	}
	if !k.ready.Load() {
		return errors.New("draining")
	}
	return ctx.Err()
}

// The pod allows 30s including its 4s preStop. Leave 2s of margin.
func (k *Kelon) shutdown() {
	k.ready.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Second)
	defer cancel()
	// Keep accepting requests during endpoint propagation, including outside Kubernetes.
	time.Sleep(4 * time.Second)
	k.drain(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.stopEngine(ctx)
		for _, resource := range k.resources {
			if err := resource.Close(ctx); err != nil {
				k.logger.Warn(err)
			}
		}
		k.metricsProvider.Shutdown(ctx)
		k.traceProvider.Shutdown(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		k.logger.Warn("shutdown deadline reached")
	}
}

func (k *Kelon) drain(ctx context.Context) {
	stopped := make(chan error, 2)
	count := 0
	for _, proxy := range []api.ClientProxy{k.proxy, k.envoyProxy} {
		if proxy != nil {
			count++
			go func() { stopped <- proxy.Stop(15 * time.Second) }()
		}
	}
	for range count {
		select {
		case err := <-stopped:
			if err != nil {
				k.logger.Warn(err)
			}
		case <-ctx.Done():
			k.logger.Warn("drain timed out")
			return
		}
	}
}
