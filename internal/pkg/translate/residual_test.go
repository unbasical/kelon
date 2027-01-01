package translate

import (
	"context"
	"errors"
	"testing"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/constants"
	"github.com/unbasical/kelon/pkg/data"
	internalErrors "github.com/unbasical/kelon/pkg/errors"
	"github.com/unbasical/kelon/pkg/telemetry"
	"github.com/unbasical/kelon/pkg/translate"
)

type auditDB struct {
	data.Datastore
	err error
}

func (d auditDB) Execute(context.Context, data.Node) (bool, error) { return d.err == nil, d.err }

func TestDatastoreErrorTakesPrecedence(t *testing.T) {
	var a data.Datastore = auditDB{}
	var b data.Datastore = auditDB{err: errors.New("offline")}
	x := astTranslator{configured: true, config: &translate.AstTranslatorConfig{Datastores: map[string]*data.Datastore{"a": &a, "b": &b}}, appConf: &configs.AppConfig{MetricsProvider: telemetry.NewNoopMetricProvider(), TraceProvider: telemetry.NewNoopTraceProvider()}}
	ctx := context.WithValue(context.Background(), constants.ContextKeyRegoPackage, "example")
	counts := map[string]int{}
	for i := 0; i < 100; i++ {
		res, e := x.Process(ctx, &rego.PartialQueries{Queries: []ast.Body{ast.MustParseBody(`data.a.thing[i].id = "test"`), ast.MustParseBody(`data.b.other[j].id = "test"`)}}, []string{"a", "b"})
		if e != nil {
			counts[e.Error()]++
		} else if res {
			counts["allow"]++
		}
	}
	t.Log(counts)
	if counts["allow"] != 0 || counts["offline"] != 100 {
		t.Fail()
	}
}

func TestMalformedResidual(t *testing.T) {
	_, err := newAstPreprocessor().Process(t.Context(), []ast.Body{ast.MustParseBody("data.a.thing = 1")}, []string{"a"})
	var invalid internalErrors.InvalidRequestTranslation
	if !errors.As(err, &invalid) {
		t.Fatalf("expected invalid translation for missing row, got %v", err)
	}
	_, err = newAstProcessor(false, false).Process(t.Context(), ast.MustParseBody("1 = 1"))
	if !errors.As(err, &invalid) {
		t.Fatalf("expected invalid translation for missing entity, got %v", err)
	}
}
