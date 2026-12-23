package core

import (
	"context"
	"os"

	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/data"
	"github.com/unbasical/kelon/internal/pkg/opa"
	"github.com/unbasical/kelon/internal/pkg/request"
	"github.com/unbasical/kelon/internal/pkg/telemetry"
	"github.com/unbasical/kelon/internal/pkg/translate"
)

func (k *Kelon) StartValidate() {
	if !k.configured {
		k.logger.Fatalf("Kelon was not configured! Please call Configure()!")
	}

	k.makeConfigWatcher(config.FileConfigLoader{}, k.config.ConfigWatcherPath)

	confLoader := config.FileConfigLoader{FilePath: *k.config.ConfigPath}
	loadedConf, err := confLoader.Load()
	if err != nil {
		k.logger.Fatalln("Unable to parse configuration: ", err.Error())
	}

	// Create logging file
	if k.config.QueryOutputFilename != nil && *k.config.QueryOutputFilename != "" {
		f, fileErr := os.Create(*k.config.QueryOutputFilename)
		if fileErr != nil {
			k.logger.Fatalln("Unable to parse crate file: ", fileErr.Error())
		}

		defer func(f *os.File) {
			_ = f.Close()
		}(f)

		k.dsLoggingWriter = f
	}

	ctx := context.Background()
	// Configure application
	var (
		config     = new(config.AppConfig)
		compiler   = opa.NewPolicyCompiler()
		parser     = request.NewURLProcessor()
		mapper     = request.NewPathMapper()
		translator = translate.NewAstTranslator()
	)

	// Build config
	config.APIMappings = loadedConf.APIMappings
	config.DatastoreSchemas = loadedConf.DatastoreSchemas
	config.Datastores = loadedConf.Datastores
	config.OPA = loadedConf.OPA
	config.MetricsProvider = telemetry.NewNoopMetricProvider()
	k.metricsProvider = config.MetricsProvider // Stopped gracefully later on
	config.TraceProvider = telemetry.NewNoopTraceProvider()
	k.traceProvider = config.TraceProvider // Stopped gracefully later on

	serverConf := k.makeServerConfig(compiler, parser, mapper, translator, loadedConf)

	config.CallOperands, err = data.LoadAllCallOperands(config.Datastores, k.config.OperandDir)
	if err != nil {
		k.logger.Fatalln(err.Error())
	}

	err = (*serverConf.Compiler).Configure(config, &serverConf.PolicyCompilerConfig)
	if err != nil {
		k.logger.Fatalln(err.Error())
	}

	body, err := parseBodyFromString(*k.config.InputBody)
	if err != nil {
		k.logger.Fatalln(err.Error())
	}

	// Execute Request
	_, err = compiler.Execute(ctx, body)
	if err != nil {
		k.logger.Fatalln(err.Error())
	}
}
