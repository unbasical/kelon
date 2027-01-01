package request

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/request"
)

func TestPathMapper_Map(t *testing.T) {
	postOnly := []*configs.APIMapping{
		{Path: "/v1/namespaces$", Package: "create", Methods: []string{"POST"}},
	}
	lowercaseMethods := []*configs.APIMapping{
		{Path: "/apps/[\\d]+", Package: "apps", Methods: []string{"get", "delete"}},
	}
	noMethods := []*configs.APIMapping{
		{Path: "/apps/.*", Package: "apps"},
	}
	specificAndDefault := []*configs.APIMapping{
		{Path: "/apps/[\\d]+", Package: "any"},
		{Path: "/apps/[\\d]+", Package: "get", Methods: []string{"GET"}},
	}

	type testCase struct {
		name        string
		prefix      string
		mappings    []*configs.APIMapping
		method      string
		path        string
		wantPackage string // empty: want request.PathNotFoundError
	}
	tests := []testCase{
		{name: "listed method matches", mappings: postOnly, method: "POST", path: "/v1/namespaces", wantPackage: "create"},
		// GET ends in T, like POST: a character class over the method names matched it.
		{name: "method sharing last letter does not match", mappings: postOnly, method: "GET", path: "/v1/namespaces"},
		{name: "unlisted method does not match", mappings: postOnly, method: "PUT", path: "/v1/namespaces"},
		{name: "non-default method does not match", mappings: postOnly, method: "OPTIONS", path: "/v1/namespaces"},
		{name: "lowercase config method matches GET", prefix: "/api", mappings: lowercaseMethods, method: "GET", path: "/api/apps/1", wantPackage: "apps"},
		{name: "lowercase config method matches DELETE", prefix: "/api", mappings: lowercaseMethods, method: "DELETE", path: "/api/apps/1", wantPackage: "apps"},
		{name: "method missing from lowercase config does not match", prefix: "/api", mappings: lowercaseMethods, method: "POST", path: "/api/apps/1"},
		{name: "method-specific mapping wins over its default", prefix: "/api", mappings: specificAndDefault, method: "GET", path: "/api/apps/1", wantPackage: "get"},
		{name: "default mapping matches other methods", prefix: "/api", mappings: specificAndDefault, method: "DELETE", path: "/api/apps/1", wantPackage: "any"},
	}
	for _, method := range defaultMethods {
		tests = append(tests, testCase{
			name: "mapping without methods matches default " + method, prefix: "/api", mappings: noMethods,
			method: method, path: "/api/apps/1", wantPackage: "apps",
		})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mapper := newConfiguredMapper(t, tt.prefix, tt.mappings...)

			out, err := mapRequest(t, mapper, tt.method, tt.path)

			if tt.wantPackage == "" {
				assert.ErrorAs(t, err, new(request.PathNotFoundError))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantPackage, out.Package)
		})
	}
}

func newConfiguredMapper(t *testing.T, prefix string, mappings ...*configs.APIMapping) *pathMapper {
	t.Helper()
	enabled := true
	mapper := &pathMapper{appConf: &configs.AppConfig{ExternalConfig: configs.ExternalConfig{
		APIMappings: []*configs.DatastoreAPIMapping{{
			Prefix:         prefix,
			Authentication: &enabled,
			Authorization:  &enabled,
			Mappings:       mappings,
		}},
	}}}
	if err := mapper.generateMappings(); err != nil {
		t.Fatalf("generateMappings: %v", err)
	}
	mapper.configured = true
	return mapper
}

func mapRequest(t *testing.T, mapper *pathMapper, method, path string) (*request.MapperOutput, error) {
	t.Helper()
	return mapper.Map(&request.Input{Method: method, URL: &url.URL{Path: path}})
}

func TestRequiredQueries(t *testing.T) {
	mapper := newConfiguredMapper(t, "", &configs.APIMapping{Path: "/example$", Methods: []string{"GET"}, Queries: []string{"filter", "id"}})
	for query, want := range map[string]bool{"filter=x&id=1": true, "id=1&filter=x": true, "id=1": false, "": false} {
		_, err := mapper.Map(&request.Input{Method: "GET", URL: &url.URL{Path: "/example", RawQuery: query}})
		if (err == nil) != want {
			t.Errorf("query %q: %v", query, err)
		}
	}
}
