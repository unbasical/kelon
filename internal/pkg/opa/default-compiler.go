package opa

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/open-policy-agent/opa/v1/plugins"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/constants"
	"github.com/unbasical/kelon/pkg/constants/logging"
	internalErrors "github.com/unbasical/kelon/pkg/errors"
	"github.com/unbasical/kelon/pkg/opa"
	"github.com/unbasical/kelon/pkg/request"
	"maps"
	"time"
)

type policyCompiler struct {
	configured bool
	appConfig  *configs.AppConfig
	config     *opa.PolicyCompilerConfig
	engine     *OPA
}

// NewPolicyCompiler returns a new instance of the default implementation of the opa.PolicyCompiler.
func NewPolicyCompiler() opa.PolicyCompiler {
	return &policyCompiler{
		configured: false,
		config:     nil,
	}
}

// GetEngine - see opa.EngineProvider
func (compiler *policyCompiler) GetEngine() *plugins.Manager {
	return compiler.engine.manager
}

// Configure - see Configure from opa.PolicyCompiler
func (compiler *policyCompiler) Configure(appConf *configs.AppConfig, compConf *opa.PolicyCompilerConfig) error {
	// Exit if already configured
	if compiler.configured {
		return nil
	}

	if e := initDependencies(compConf, appConf); e != nil {
		return errors.Wrap(e, "PolicyCompiler: Error while initializing dependencies.")
	}

	// Start OPA in background
	engine, err := startOPA(compConf.OPAConfig, *compConf.RegoDir)
	if err != nil {
		return errors.Wrap(err, "PolicyCompiler: Error while starting OPA.")
	}

	// Assign variables
	compiler.engine = engine
	compiler.appConfig = appConf
	compiler.config = compConf
	compiler.configured = true
	logging.LogForComponent("policyCompiler").Infoln("Configured PolicyCompiler")
	return nil
}

// Execute expects a map with the following structure:
//
// - input
//   - method: match policy on HTTP method
//   - path: match policy on HTTP path
func (compiler *policyCompiler) Execute(ctx context.Context, requestBody map[string]any) (*opa.Decision, error) {
	// Validate if policy compiler was configured correctly
	if !compiler.configured {
		return nil, errors.Errorf("PolicyCompiler was not configured! Please call Configure(). ")
	}

	start := time.Now()
	decision, err := compiler.evaluate(ctx, requestBody)
	labels := map[string]string{constants.LabelPolicyDecision: "error"}
	if decision != nil {
		labels[constants.LabelRegoPackage] = decision.Package
		if err == nil {
			if decision.Allow {
				labels[constants.LabelPolicyDecision] = "allow"
			} else {
				labels[constants.LabelPolicyDecision] = "deny"
				reason := "Unauthorized"
				if !decision.Verify {
					reason = "Unauthenticated"
				}
				labels[constants.LabelPolicyDecisionReason] = reason
			}
		}
	}
	compiler.appConfig.MetricsProvider.UpdateHistogramMetric(ctx, constants.InstrumentDecisionDuration, time.Since(start).Milliseconds(), labels)
	return decision, err
}

func (compiler *policyCompiler) evaluate(ctx context.Context, requestBody map[string]any) (*opa.Decision, error) {
	// Extract input
	for rootKey := range requestBody {
		if rootKey != "input" {
			logging.LogForComponent("policyCompiler").Warnf("Request field %q which will be ignored!", rootKey)
		}
	}

	rawInput, exists := requestBody[constants.Input]
	if !exists {
		return nil, internalErrors.InvalidInput{Msg: "PolicyCompiler: Incoming requestBody had no field 'input'!"}
	}

	input, ok := rawInput.(map[string]any)
	if !ok {
		return nil, internalErrors.InvalidInput{Msg: "PolicyCompiler: Field 'input' in requestBody body was no nested JSON object!"}
	}
	logging.LogForComponent("policyCompiler").Debugf("Received input: %+v", input)

	path, err := extractURLFromRequestBody(input)
	if err != nil {
		return nil, err
	}

	method, err := extractMethodFromRequestBody(input)
	if err != nil {
		return nil, err
	}

	output, err := (*compiler.config.PathProcessor).Process(&request.Input{Method: method, URL: path})
	if err != nil {
		return nil, err
	}
	input = maps.Clone(input)
	input["method"] = method
	input["queries"] = output.Queries
	input["path"] = output.Path
	// Authentication
	verify, err := compiler.authenticate(ctx, input, output)
	if err != nil || !verify {
		return &opa.Decision{Verify: verify, Allow: false, Package: output.Package, Method: method, Path: path.String()}, err
	}

	// Authorization
	allow, err := compiler.authorize(ctx, input, output)
	return &opa.Decision{Verify: verify, Allow: allow, Package: output.Package, Method: method, Path: path.String()}, err
}

func (compiler *policyCompiler) authenticate(ctx context.Context, input map[string]any, output *request.PathProcessorOutput) (bool, error) {
	if output.Authentication {
		return compiler.evalFunction(ctx, "verify", input, output)
	}
	return true, nil
}

func (compiler *policyCompiler) authorize(ctx context.Context, input map[string]any, output *request.PathProcessorOutput) (bool, error) {
	if output.Authorization {
		return compiler.evalFunction(ctx, "allow", input, output)
	}
	return true, nil
}

func anyQuerySucceeded(queries *rego.PartialQueries) bool {
	// If there are no queries, we are done
	if len(queries.Queries) == 0 {
		return true
	}
	// Or if there is one query which succeeded
	for _, q := range queries.Queries {
		if len(q) == 0 {
			return true
		}
	}

	return false
}

func (compiler *policyCompiler) evalFunction(ctx context.Context, function string, input map[string]any, output *request.PathProcessorOutput) (bool, error) {
	// Compile mapped path
	queries, err := compiler.opaCompile(ctx, input, function, output)
	if err != nil {
		return false, err
	}

	// OPA decided denied
	if queries.Queries == nil {
		return false, nil
	}
	// Check if any query succeeded
	if done := anyQuerySucceeded(queries); done {
		return true, nil
	}

	// Otherwise translate ast
	return (*compiler.config.Translator).Process(context.WithValue(ctx, constants.ContextKeyRegoPackage, output.Package), queries, output.Datastores)
}

func (compiler *policyCompiler) opaCompile(ctx context.Context, input map[string]any, function string, output *request.PathProcessorOutput) (*rego.PartialQueries, error) {
	// Extract parameters for partial evaluation
	opts := compiler.extractOpaOpts(output)

	query := fmt.Sprintf("data.%s.%s == true", output.Package, function)
	logging.LogForComponent("policyCompiler").Debugf("Sending query=%s", query)

	// Compile clientRequest and return answer
	queries, err := compiler.engine.PartialEvaluate(ctx, input, query, opts...)
	if err == nil {
		if log.IsLevelEnabled(log.DebugLevel) {
			for _, q := range queries.Queries {
				log.Debugf("[%+v]", q)
			}
		}
		return queries, nil
	}
	return nil, err
}

func extractMethodFromRequestBody(input map[string]any) (string, error) {
	if inputMethod, ok := input["method"]; ok {
		if m, ok := inputMethod.(string); ok {
			return strings.ToUpper(m), nil
		}
		return "", internalErrors.InvalidInput{Msg: fmt.Sprintf("PolicyCompiler: Attribute 'method' of request body was not of type string! Type was %T", inputMethod)}
	}
	return "", internalErrors.InvalidInput{Msg: "PolicyCompiler: Object 'input' of request body didn't contain a 'method'"}
}

func extractURLFromRequestBody(input map[string]any) (*url.URL, error) {
	sentPath, hasPath := input["path"]
	if hasPath {
		switch sentURL := sentPath.(type) {
		case string:
			parsed, urlError := url.Parse(sentURL)
			if urlError == nil {
				return parsed, nil
			}
			return nil, internalErrors.InvalidInput{Cause: urlError, Msg: "PolicyCompiler: Field 'path' from request body is no valid URL"}
		case []any:
			stringedURL := make([]string, len(sentURL))
			for i, v := range sentURL {
				stringedURL[i] = fmt.Sprint(v)
			}
			parsed, urlError := url.Parse("/" + strings.Join(stringedURL, "/"))
			if urlError == nil {
				return parsed, nil
			}
			return nil, internalErrors.InvalidInput{Cause: urlError, Msg: "PolicyCompiler: Field 'path' from request body is no valid URL"}
		default:
			return nil, internalErrors.InvalidInput{Msg: fmt.Sprintf("PolicyCompiler: Attribute 'path' of request body was not of type string! Type was %T", sentURL)}
		}
	}
	return nil, internalErrors.InvalidInput{Msg: "PolicyCompiler: Object 'input' of request body didn't contain a 'path'. "}
}

func (compiler *policyCompiler) extractOpaOpts(output *request.PathProcessorOutput) []func(*rego.Rego) {
	unknowns := make([]string, len(output.Datastores))
	for i, datastore := range output.Datastores {
		unknowns[i] = fmt.Sprintf("data.%s", datastore)
	}
	logging.LogForComponent("policyCompiler").Debugf("Sending unknowns %+v", unknowns)
	return []func(*rego.Rego){
		rego.Unknowns(unknowns),
	}
}

func initDependencies(compConf *opa.PolicyCompilerConfig, appConf *configs.AppConfig) error {
	// Configure PathProcessor
	if compConf.PathProcessor == nil {
		return errors.Errorf("PolicyCompiler: PathProcessor not configured!")
	}
	parser := *compConf.PathProcessor
	if err := parser.Configure(appConf, &compConf.PathProcessorConfig); err != nil {
		return err
	}
	// Configure AstTranslator
	if compConf.Translator == nil {
		return errors.Errorf("PolicyCompiler: Translator not configured!")
	}
	translator := *compConf.Translator
	return translator.Configure(appConf, &compConf.AstTranslatorConfig)
}

func startOPA(conf any, regosPath string) (*OPA, error) {
	ctx := context.Background()
	engine, err := NewOPA(ctx, regosPath, conf)
	if err != nil {
		return nil, errors.Wrap(err, "Failed to initialize OPA!")
	}

	if err := engine.Start(ctx); err != nil {
		return nil, errors.Wrap(err, "Failed to start OPA!")
	}

	return engine, nil
}
