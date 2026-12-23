package request

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/unbasical/kelon/internal/pkg/config"
)

func TestPathMapper_Map(t *testing.T) {
	postOnly := []*config.APIMapping{
		{Path: "/v1/namespaces$", Package: "create", Methods: []string{"POST"}},
	}
	lowercaseMethods := []*config.APIMapping{
		{Path: "/apps/[\\d]+", Package: "apps", Methods: []string{"get", "delete"}},
	}
	noMethods := []*config.APIMapping{
		{Path: "/apps/.*", Package: "apps"},
	}
	specificAndDefault := []*config.APIMapping{
		{Path: "/apps/[\\d]+", Package: "any"},
		{Path: "/apps/[\\d]+", Package: "get", Methods: []string{"GET"}},
	}

	type testCase struct {
		name        string
		prefix      string
		mappings    []*config.APIMapping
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
				assert.ErrorAs(t, err, new(PathNotFoundError))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantPackage, out.Package)
		})
	}
}

func newConfiguredMapper(t *testing.T, prefix string, mappings ...*config.APIMapping) *pathMapper {
	t.Helper()
	enabled := true
	mapper := &pathMapper{appConf: &config.AppConfig{ExternalConfig: config.ExternalConfig{
		APIMappings: []*config.DatastoreAPIMapping{{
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

func mapRequest(t *testing.T, mapper *pathMapper, method, path string) (*MapperOutput, error) {
	t.Helper()
	return mapper.Map(&pathMapperInput{Method: method, URL: &url.URL{Path: path}})
}
