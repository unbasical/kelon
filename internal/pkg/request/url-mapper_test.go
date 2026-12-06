package request

import (
	"net/url"
	"testing"

	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/request"
)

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
	return mapper.Map(&pathMapperInput{Method: method, URL: &url.URL{Path: path}})
}

func TestMappingMethodsMatchWholeMethodNames(t *testing.T) {
	mapper := newConfiguredMapper(t, "",
		&configs.APIMapping{Path: "/v1/namespaces$", Package: "create", Methods: []string{"POST"}},
	)

	cases := []struct {
		method string
		match  bool
	}{
		{"POST", true},
		// GET ends in T, like POST: a character class over the method names matched it.
		{"GET", false},
		{"PUT", false},
		{"OPTIONS", false},
	}
	for _, c := range cases {
		out, err := mapRequest(t, mapper, c.method, "/v1/namespaces")
		if c.match && (err != nil || out.Package != "create") {
			t.Errorf("%s /v1/namespaces: want package create, got %v, %v", c.method, out, err)
		}
		if !c.match {
			if _, notFound := err.(request.PathNotFoundError); !notFound {
				t.Errorf("%s /v1/namespaces: want PathNotFoundError, got %v, %v", c.method, out, err)
			}
		}
	}
}

func TestMappingMethodsAreCaseInsensitiveInConfig(t *testing.T) {
	mapper := newConfiguredMapper(t, "/api",
		&configs.APIMapping{Path: "/apps/[\\d]+", Package: "apps", Methods: []string{"get", "delete"}},
	)

	for _, method := range []string{"GET", "DELETE"} {
		if out, err := mapRequest(t, mapper, method, "/api/apps/1"); err != nil || out.Package != "apps" {
			t.Errorf("%s /api/apps/1: want package apps, got %v, %v", method, out, err)
		}
	}
	if _, err := mapRequest(t, mapper, "POST", "/api/apps/1"); err == nil {
		t.Errorf("POST /api/apps/1: want no match")
	}
}

func TestMappingWithoutMethodsMatchesTheDefaultMethods(t *testing.T) {
	mapper := newConfiguredMapper(t, "/api", &configs.APIMapping{Path: "/apps/.*", Package: "apps"})

	for _, method := range defaultMethods {
		if out, err := mapRequest(t, mapper, method, "/api/apps/1"); err != nil || out.Package != "apps" {
			t.Errorf("%s /api/apps/1: want package apps, got %v, %v", method, out, err)
		}
	}
}

func TestMethodSpecificMappingStillWinsOverItsDefault(t *testing.T) {
	mapper := newConfiguredMapper(t, "/api",
		&configs.APIMapping{Path: "/apps/[\\d]+", Package: "any"},
		&configs.APIMapping{Path: "/apps/[\\d]+", Package: "get", Methods: []string{"GET"}},
	)

	if out, err := mapRequest(t, mapper, "GET", "/api/apps/1"); err != nil || out.Package != "get" {
		t.Errorf("GET: want package get, got %v, %v", out, err)
	}
	if out, err := mapRequest(t, mapper, "DELETE", "/api/apps/1"); err != nil || out.Package != "any" {
		t.Errorf("DELETE: want package any, got %v, %v", out, err)
	}
}
