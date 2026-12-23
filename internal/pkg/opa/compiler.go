// Package opa contains components that generate decisions on incoming requests.
//
// This is done by using OPA's partial evaluation API and then translating the partial evaluated
// result into Datastore native query statements which will be used to make the final decision.
package opa

import (
	"context"

	"github.com/open-policy-agent/opa/v1/plugins"
	"github.com/unbasical/kelon/internal/pkg/config"
	"github.com/unbasical/kelon/internal/pkg/request"
	"github.com/unbasical/kelon/internal/pkg/translate"
	"github.com/unbasical/kelon/internal/pkg/watcher"
)

// PolicyCompilerConfig contains all configuration needed by a single opa.PolicyCompiler to run.
//
// Note that this configuration also contains all configurations for nested components. With this in mind, an
// instance of a PolicyCompiler can be seen as a standalone thread with all its subcomponents attached to it.
// As a result, two PolicyCompilers should be able to run in parallel.
type PolicyCompilerConfig struct {
	RegoDir       *string
	Prefix        *string
	OPAConfig     any
	PathProcessor *request.PathProcessor
	Translator    *translate.AstTranslator
	ConfigWatcher *watcher.ConfigWatcher
	translate.AstTranslatorConfig
	request.PathProcessorConfig
	AccessDecisionLogLevel string
}

// Decision represents a policy decision
type Decision struct {
	Verify  bool
	Allow   bool
	Package string
	Path    string
	Method  string
}

// PolicyCompiler is the interface that makes final decisions on incoming requests.
//
// Its main task is to parse the incoming requests, compile them using OPA's partial evaluation,
// translate the partial evaluated AST into a datastore's native query (which will be executed) and evaluate the query result.
//
// Note that this component also has access to all sub-components. With this in mind, an
// instance of a PolicyCompiler can be seen as a standalone thread with all its subcomponents attached to it.
// As a result, two PolicyCompilers should be able to run in parallel.
type PolicyCompiler interface {

	// Configure first triggers the Configure method of all sub-components and afterwards configures the PolicyCompiler itself.
	// Please note that Configure has to be called once before the component can be used (Otherwise Execute will return an error)!
	//
	// If any sub-component or the PolicyCompiler itself fails during this process, the encountered error will be returned (otherwise nil).
	Configure(appConfig *config.AppConfig, compConfig *PolicyCompilerConfig) error

	// GetEngine returns the underlying open policy agent which is running inside the PolicyCompiler.
	GetEngine() *plugins.Manager

	// Execute partially evaluates the Rego query and transpiles the unknowns to database queries and executes them.
	Execute(ctx context.Context, request map[string]any) (*Decision, error)
}
