package main

import (
	"os"
	"strings"

	"github.com/alecthomas/kingpin/v2"
	log "github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/core"
	"github.com/unbasical/kelon/internal/pkg/util"
	"github.com/unbasical/kelon/internal/pkg/version"
)

//nolint:gochecknoglobals,gocritic
var (
	app = kingpin.New("kelon", "Kelon policy enforcer.")

	// Commands
	run      = app.Command("run", "Run kelon in production mode.")
	validate = app.Command("validate", "Run kelon in validate mode: validate policies by printing resulting datastore queries")

	// Config paths
	configurationPath = app.Flag("config", "Path to the configuration yaml.").Short('k').Default("./kelon.yml").Envar("KELON_CONF").ExistingFile()
	configWatcherPath = app.Flag("config-watcher-path", "Path where the config watcher should listen for changes.").Envar("CONFIG_WATCHER_PATH").ExistingDir()
	regoDir           = app.Flag("rego-dir", "Dir containing .rego files which will be loaded into OPA.").Short('r').Envar("REGO_DIR").ExistingDir()
	operandDir        = app.Flag("call-operand-dir", "Dir containing .yaml files which contain the call operand configuration for the datastores").Short('c').Envar("CALL_OPERANDS_DIR").ExistingDir()

	// Additional config
	pathPrefix     = app.Flag("path-prefix", "Prefix of OPA's Data- and Policy-API on the auth and management servers.").Default("/v1").Envar("PATH_PREFIX").String()
	astSkipUnknown = app.Flag("ast-skip-unknown", "Skip unknown parts in the AST and only log as warning.").Default("false").Envar("AST_SKIP_UNKNOWN").Bool()

	// Logging
	logLevel               = app.Flag("log-level", "Log-Level for Kelon. Must be one of [DEBUG, INFO, WARN, ERROR]").Default("INFO").Envar("LOG_LEVEL").Enum("DEBUG", "INFO", "WARN", "ERROR", "debug", "info", "warn", "error")
	logFormat              = app.Flag("log-format", "Log-Format for Kelon. Must be one of [TEXT, JSON]").Default("TEXT").Envar("LOG_FORMAT").Enum("TEXT", "JSON")
	accessDecisionLogLevel = app.Flag("access-decision-log-level", "Access decision Log-Level for Kelon. Must be one of [ALL, ALLOW, DENY, NONE]").Default("ALL").Envar("ACCESS_DECISION_LOG_LEVEL").Enum("ALL", "ALLOW", "DENY", "NONE", "all", "allow", "deny", "none")

	// Configs for the servers. An empty host listens on all interfaces.
	managementHost         = app.Flag("management-host", "Host the management server, which serves /health, /metrics and OPA's Policy-API, listens on. Empty for all interfaces.").Envar("MANAGEMENT_HOST").String()
	managementPort         = app.Flag("management-port", "Port of the management server.").Default("8182").Envar("MANAGEMENT_PORT").Uint16()
	ingressHTTPEnabled     = app.Flag("ingress-http-enabled", "Enable/Disable the HTTP ingress, which decides on requests via OPA's Data-API.").Default("true").Envar("INGRESS_HTTP_ENABLED").Bool()
	ingressHTTPHost        = app.Flag("ingress-http-host", "Host the HTTP ingress listens on. Empty for all interfaces.").Envar("INGRESS_HTTP_HOST").String()
	ingressHTTPPort        = app.Flag("ingress-http-port", "Port of the HTTP ingress.").Default("8181").Envar("INGRESS_HTTP_PORT").Uint16()
	ingressEnvoyEnabled    = app.Flag("ingress-envoy-enabled", "Enable/Disable the Envoy ingress, which decides on requests via Envoy's ext_authz gRPC API, i.e. to integrate kelon with Istio.").Default("false").Envar("INGRESS_ENVOY_ENABLED").Bool()
	ingressEnvoyHost       = app.Flag("ingress-envoy-host", "Host the Envoy ingress listens on. Empty for all interfaces.").Envar("INGRESS_ENVOY_HOST").String()
	ingressEnvoyPort       = app.Flag("ingress-envoy-port", "Port of the Envoy ingress.").Default("9191").Envar("INGRESS_ENVOY_PORT").Uint16()
	ingressEnvoyDryRun     = app.Flag("ingress-envoy-dry-run", "Enable/Disable the dry run of the Envoy ingress, which allows every request but logs the actual decision.").Default("false").Envar("INGRESS_ENVOY_DRY_RUN").Bool()
	ingressEnvoyReflection = app.Flag("ingress-envoy-reflection", "Enable/Disable the gRPC reflection of the Envoy ingress.").Default("true").Envar("INGRESS_ENVOY_REFLECTION").Bool()

	// Configs for telemetry
	metricProvider           = app.Flag("metric-provider", "Provider that is used for metrics [Prometheus|OTLP]").Envar("METRIC_PROVIDER").Enum("Prometheus", "prometheus", "OTLP", "otlp")
	traceProvider            = app.Flag("trace-provider", "Provider that is used for tracing [OTLP]").Envar("TRACE_PROVIDER").Enum("OTLP", "otlp")
	otlpServiceName          = app.Flag("otlp-service-name", "If traces are exported with OTLP, this specifies the service name that is propagated inside child traces").Envar("OTLP_SERVICE_NAME").Default("kelon").String()
	otlpMetricExportProtocol = app.Flag("otlp-metric-export-protocol", "If metrics are exported with OTLP, select the protocol to use [http|grpc]").Default("http").Envar("OTLP_METRIC_EXPORT_PROTOCOL").Enum("http", "grpc")
	otlpMetricExportEndpoint = app.Flag("otlp-metric-export-endpoint", "If metrics are exported with OTLP, this is the endpoint they will be exported to").Envar("OTLP_METRIC_EXPORT_ENDPOINT").String()
	otlpTraceExportProtocol  = app.Flag("otlp-trace-export-protocol", "If traces are exported with OTLP, select the protocol to use [http|grpc]").Default("http").Envar("OTLP_TRACE_EXPORT_PROTOCOL").Enum("http", "grpc")
	otlpTraceExportEndpoint  = app.Flag("otlp-trace-export-endpoint", "If traces are exported with OTLP, this is the endpoint they will be exported to").Envar("OTLP_TRACE_EXPORT_ENDPOINT").String()

	// Configs for validate mode
	inputBody           = app.Flag("input-body", "Input Body to use in dry run mode").Envar("DRY_INPUT_BODY").String()
	queryOutputFilename = app.Flag("query-output", "File to write the Query to (JSON). If not set, write to stdout using logging format").Envar("QUERY_OUTPUT_FILE").String()
)

func main() {
	app.HelpFlag.Short('h')
	app.Version(version.Version)

	// Process args and initialize logger
	log.SetFormatter(&log.TextFormatter{
		FullTimestamp: true,
	})

	cmd := kingpin.MustParse(app.Parse(os.Args[1:]))

	log.SetOutput(os.Stdout)
	// Set log format
	setLogFormat()
	// Set log level
	setLogLevel()
	// Log startup log with version
	logging.LogForComponent("main").Infof("Kelon starting with version %s...", version.Version)

	config := core.KelonConfiguration{
		ConfigPath:               configurationPath,
		ConfigWatcherPath:        configWatcherPath,
		RegoDir:                  regoDir,
		OperandDir:               operandDir,
		PathPrefix:               pathPrefix,
		AstSkipUnknown:           astSkipUnknown,
		AccessDecisionLogLevel:   accessDecisionLogLevel,
		ManagementHost:           managementHost,
		ManagementPort:           managementPort,
		IngressHTTPEnabled:       ingressHTTPEnabled,
		IngressHTTPHost:          ingressHTTPHost,
		IngressHTTPPort:          ingressHTTPPort,
		IngressEnvoyEnabled:      ingressEnvoyEnabled,
		IngressEnvoyHost:         ingressEnvoyHost,
		IngressEnvoyPort:         ingressEnvoyPort,
		IngressEnvoyDryRun:       ingressEnvoyDryRun,
		IngressEnvoyReflection:   ingressEnvoyReflection,
		MetricProvider:           metricProvider,
		TraceProvider:            traceProvider,
		OtlpMetricExportProtocol: otlpMetricExportProtocol,
		OtlpMetricExportEndpoint: otlpMetricExportEndpoint,
		OtlpServiceName:          otlpServiceName,
		OtlpTraceExportProtocol:  otlpTraceExportProtocol,
		OtlpTraceExportEndpoint:  otlpTraceExportEndpoint,
		Validate:                 false,
		InputBody:                inputBody,
		QueryOutputFilename:      queryOutputFilename,
	}

	kelon := core.Kelon{}

	switch cmd {
	case run.FullCommand():
		kelon.Configure(&config)
		kelon.Start()

	case validate.FullCommand():
		config.Validate = true
		kelon.Configure(&config)
		kelon.StartValidate()

	default:
		logging.LogForComponent("main").Fatal("Started Kelon with a unknown command!")
	}
}

func setLogFormat() {
	switch *logFormat {
	case "JSON":
		log.SetFormatter(util.UTCFormatter{Formatter: &log.JSONFormatter{}})
	default:
		log.SetFormatter(util.UTCFormatter{Formatter: &log.TextFormatter{FullTimestamp: true}})
	}
}

func setLogLevel() {
	switch strings.ToUpper(*logLevel) {
	case "INFO":
		log.SetLevel(log.InfoLevel)
	case "DEBUG":
		log.SetLevel(log.DebugLevel)
	case "WARN":
		log.SetLevel(log.WarnLevel)
	case "ERROR":
		log.SetLevel(log.ErrorLevel)
	}
	logging.LogForComponent("main").Infof("Kelon starting with log level %q...", *logLevel)
}
