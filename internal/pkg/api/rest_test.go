package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/plugins"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
	"github.com/stretchr/testify/require"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/api"
	"github.com/unbasical/kelon/pkg/telemetry"
)

func proxyStub(t *testing.T) *restProxy {
	m, err := plugins.New([]byte("{}"), "test", inmem.New())
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Stop(context.Background()) })
	return &restProxy{engine: m, pathPrefix: "/custom", router: http.NewServeMux(), appConf: &configs.AppConfig{MetricsProvider: telemetry.NewNoopMetricProvider(), TraceProvider: telemetry.NewNoopTraceProvider()}, config: &api.ClientProxyConfig{}}
}

func TestMissingPolicy(t *testing.T) {
	p := proxyStub(t)
	if err := p.registerRoutes(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	p.router.ServeHTTP(w, httptest.NewRequest("GET", "/custom/policies/missing", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestDataOwnership(t *testing.T) {
	for _, local := range []bool{false, true} {
		p := proxyStub(t)
		p.config.LocalWrites = local
		if err := p.registerRoutes(t.Context()); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("PUT", "/custom/data/example", strings.NewReader("true"))
		w := httptest.NewRecorder()
		p.router.ServeHTTP(w, r)
		store := p.engine.Store
		ctx := r.Context()
		tx, err := store.NewTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, readErr := store.Read(ctx, tx, storage.MustParsePath("/example"))
		store.Abort(ctx, tx)
		if local && (w.Code != 204 || v != true || readErr != nil) {
			t.Fatalf("local write: %d %v %v", w.Code, v, readErr)
		}
		if !local && (w.Code < 400 || !storage.IsNotFound(readErr)) {
			t.Fatal("replicated mode accepted mutation")
		}
	}
}

func TestReadinessIndependentOfLiveness(t *testing.T) {
	p := proxyStub(t)
	if err := p.registerRoutes(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := func(path string, want int) {
		w := httptest.NewRecorder()
		p.router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	check("/ready", 503)
	p.config.Ready = func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded health check")
		}
		return nil
	}
	check("/ready", 200)
	p.config.Ready = func(context.Context) error { return errors.New("offline") }
	check("/ready", 503)
	check("/health", 200)
}

type disconnected struct{ *httptest.ResponseRecorder }

func (disconnected) Write([]byte) (int, error) { return 0, errors.New("disconnected") }

func TestWriteFailureIsLocal(t *testing.T) {
	writeJSON(disconnected{httptest.NewRecorder()}, 200, true)
}

func TestManagedRootsAndLocalMutations(t *testing.T) {
	p := proxyStub(t)
	p.config.LocalWrites = true
	ctx := t.Context()
	require.NoError(t, p.registerRoutes(ctx))
	call := func(method, path, body string) int {
		w := httptest.NewRecorder()
		p.router.ServeHTTP(w, httptest.NewRequest(method, "/custom/"+path, strings.NewReader(body)))
		return w.Code
	}
	require.Equal(t, 204, call("PUT", "data/example", `{"a":1}`))
	require.Equal(t, 204, call("PATCH", "data/example", `[{"op":"replace","path":"/a","value":2}]`))
	require.Equal(t, 204, call("DELETE", "data/example", ""))
	store := p.engine.Store
	tx, err := store.NewTransaction(ctx, storage.WriteParams)
	require.NoError(t, err)
	roots := []string{"shared/managed"}
	require.NoError(t, bundle.WriteManifestToStore(ctx, store, tx, "owned", bundle.Manifest{Roots: &roots}))
	require.NoError(t, store.UpsertPolicy(ctx, tx, "rule", []byte("package shared.managed\nallow := true")))
	require.NoError(t, store.Write(ctx, tx, storage.AddOp, storage.MustParsePath("/shared"), map[string]any{}))
	require.NoError(t, store.Commit(ctx, tx))

	require.Equal(t, 400, call("PUT", "policies/rule", "package unmanaged\nallow := true"))
	require.Equal(t, 400, call("PATCH", "data/shared", `[{"op":"add","path":"/free","value":true},{"op":"add","path":"/managed","value":true}]`))
	tx, err = store.NewTransaction(ctx)
	require.NoError(t, err)
	defer store.Abort(ctx, tx)
	_, err = store.Read(ctx, tx, storage.MustParsePath("/shared/free"))
	require.True(t, storage.IsNotFound(err), "earlier patch must roll back")
	module, err := store.GetPolicy(ctx, tx, "rule")
	require.NoError(t, err)
	require.Contains(t, string(module), "shared.managed")
}

func TestHTTPDrainCompletesAcceptedRequest(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	p := &restProxy{server: server.Config}
	result := make(chan int, 1)
	go func() {
		resp, err := server.Client().Get(server.URL)
		if err != nil {
			result <- 0
			return
		}
		_ = resp.Body.Close()
		result <- resp.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("request did not enter HTTP handler")
	}
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	require.NoError(t, p.Stop(3*time.Second))
	require.Equal(t, http.StatusNoContent, <-result)
}
