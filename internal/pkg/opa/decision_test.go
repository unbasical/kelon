package opa_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/internal/pkg/data"
	compiler "github.com/unbasical/kelon/internal/pkg/opa"
	paths "github.com/unbasical/kelon/internal/pkg/request"
	translator "github.com/unbasical/kelon/internal/pkg/translate"
	"github.com/unbasical/kelon/pkg/constants"
	"github.com/unbasical/kelon/pkg/opa"
	"github.com/unbasical/kelon/pkg/telemetry"
)

type recorder struct {
	telemetry.MetricsProvider
	samples []constants.MetricInstrument
}

func (m *recorder) UpdateHistogramMetric(_ context.Context, metric constants.MetricInstrument, _ any, _ map[string]string) {
	m.samples = append(m.samples, metric)
}

func TestCanonicalInputAndDecisionMetrics(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "check.rego"), []byte(`package example
allow if {
 input.method == "GET"
 input.queries.kind == "item"
 some row
 data.db.items[row].id == input.path[1]
}`), 0600))
	loader := configs.ByteConfigLoader{FileBytes: []byte(`
apis:
  - datastores: [db]
    authentication: false
    mappings: [{path: "/items/.*", methods: [GET], package: example}]
datastores:
  db:
    type: postgres
    connection: {host: localhost, port: 5432, database: example, user: example, password: ""}
entity_schemas:
  db:
    public:
      entities: [{name: items}]
`)}
	cfg, err := loader.Load()
	require.NoError(t, err)
	metrics := &recorder{MetricsProvider: telemetry.NewNoopMetricProvider()}
	app := &configs.AppConfig{ExternalConfig: *cfg, MetricsProvider: metrics, TraceProvider: telemetry.NewNoopTraceProvider()}
	app.CallOperands, err = data.LoadAllCallOperands(cfg.Datastores, nil)
	require.NoError(t, err)
	parser, mapper, trans := paths.NewURLProcessor(), paths.NewPathMapper(), translator.NewAstTranslator()
	var buf bytes.Buffer
	settings := opa.PolicyCompilerConfig{RegoDir: &dir, OPAConfig: cfg.OPA, PathProcessor: &parser, Translator: &trans}
	settings.PathMapper = &mapper
	settings.Datastores = data.MakeDatastores(cfg, &buf, true)
	engine := compiler.NewPolicyCompiler()
	require.NoError(t, engine.Configure(app, &settings))
	defer engine.(opa.EngineProvider).GetEngine().Stop(context.Background())
	for _, id := range []string{"001", "1e3", "0.1000", "1"} {
		buf.Reset()
		metrics.samples = nil
		decision, err := engine.Execute(t.Context(), map[string]any{"input": map[string]any{"path": "/items/" + id + "?kind=item", "method": "get", "queries": map[string]any{"kind": "stale"}}})
		require.NoError(t, err)
		require.True(t, decision.Allow)
		var output struct{ Parameter []string }
		require.NoError(t, json.Unmarshal(buf.Bytes(), &output))
		require.Equal(t, []string{id}, output.Parameter)
		require.Equal(t, []constants.MetricInstrument{constants.InstrumentDBQueryDuration, constants.InstrumentDecisionDuration}, metrics.samples)
	}
}

func TestInvalidOPAConfig(t *testing.T) {
	_, err := compiler.NewOPA(t.Context(), "", map[string]any{"services": "invalid"})
	require.Error(t, err)
}
