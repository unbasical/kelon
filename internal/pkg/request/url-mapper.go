package request

import (
	"fmt"
	"net/url"

	"regexp"
	"sort"
	"strings"

	"github.com/pkg/errors"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/pkg/constants/logging"
	"github.com/unbasical/kelon/pkg/request"
)

type pathMapper struct {
	appConf    *configs.AppConfig
	mappings   []*compiledMapping
	configured bool
}

type compiledMapping struct {
	matcher        *regexp.Regexp
	mapping        *configs.APIMapping
	authorization  bool
	authentication bool
	importance     int
	datastores     []string
}

// NewPathMapper instantiates a request.PathMapper that handles REST-like paths.
func NewPathMapper() request.PathMapper {
	return &pathMapper{
		appConf:    nil,
		configured: false,
	}
}

func (mapper *pathMapper) Configure(appConf *configs.AppConfig) error {
	// Exit if already configured
	if mapper.configured {
		return nil
	}

	if appConf == nil {
		return errors.Errorf("PathMapper: AppConfig not configured!")
	}
	mapper.appConf = appConf
	if err := mapper.generateMappings(); err != nil {
		return errors.Wrap(err, "PathMapper: Error while parsing config")
	}
	mapper.configured = true
	logging.LogForComponent("pathMapper").Infoln("Configured PathMapper")
	return nil
}

func (mapper *pathMapper) Map(input *request.Input) (*request.MapperOutput, error) {
	if !mapper.configured {
		return nil, errors.Errorf("PathMapper was not configured! Please call Configure(). ")
	}

	if input == nil || input.URL == nil || input.Method == "" {
		return nil, errors.New("method and URL required")
	}
	var matches []*compiledMapping
	requestString := fmt.Sprintf("%s-%s", input.Method, input.URL.Path)
	query := input.URL.Query()
	for _, mapping := range mapper.mappings {
		if mapping.matcher.MatchString(requestString) && hasQueries(query, mapping.mapping.Queries) {
			matches = append(matches, mapping)
		}
	}

	// Sort by importance descending
	if len(matches) > 0 {
		sort.Slice(matches, func(i, j int) bool {
			return matches[i].importance > matches[j].importance
		})

		// Throw error if ambiguous paths are matched
		if len(matches) > 1 && matches[0].importance == matches[1].importance {
			return nil, request.PathAmbiguousError{
				RequestURL: requestString,
				FirstMatch: matches[0].mapping.Path,
				OtherMatch: matches[1].mapping.Path,
			}
		}
		logging.LogForComponent("pathMapper").Debugf("Found matching API-Mapping [%s]", matches[0].matcher.String())

		// Match found
		return &request.MapperOutput{
			Datastores:     matches[0].datastores,
			Package:        matches[0].mapping.Package,
			Authentication: matches[0].authentication,
			Authorization:  matches[0].authorization,
		}, nil
	}

	// No matches at all
	return nil, request.PathNotFoundError{
		RequestURL: requestString,
	}
}

func (mapper *pathMapper) generateMappings() error {
	for _, dsMapping := range mapper.appConf.APIMappings {
		pathPrefix := dsMapping.Prefix
		for _, mapping := range dsMapping.Mappings {
			regex, err := compileMappingRegex(pathPrefix, mapping)
			if err != nil {
				return err
			}
			mapper.mappings = append(mapper.mappings, &compiledMapping{
				matcher:        regex,
				mapping:        mapping,
				authentication: *dsMapping.Authentication,
				authorization:  *dsMapping.Authorization,
				importance:     len(pathPrefix) + len(mapping.Path) + len(mapping.Queries) + len(mapping.Methods),
				datastores:     dsMapping.Datastores,
			})
		}
	}
	return nil
}

// defaultMethods are the methods a mapping matches when it lists none.
var defaultMethods = []string{"GET", "POST", "PUT", "DELETE", "PATCH"}

// compileMappingRegex compiles the regex used for the API Mapping based on the config, including the method. Required query keys are checked separately.
// The request string it is matched against is "<METHOD>-<path>", so the method is anchored at the start and compared
// as a whole word: a mapping for POST must not match GET.
func compileMappingRegex(pathPrefix string, mapping *configs.APIMapping) (*regexp.Regexp, error) {
	methods := defaultMethods
	if len(mapping.Methods) > 0 {
		methods = mapping.Methods
	}
	quoted := make([]string, len(methods))
	for i, method := range methods {
		quoted[i] = regexp.QuoteMeta(strings.ToUpper(method))
	}
	endpointsRegex := fmt.Sprintf("^(?:%s)", strings.Join(quoted, "|"))

	regex, err := regexp.Compile(fmt.Sprintf("%s-%s%s", endpointsRegex, pathPrefix, mapping.Path))
	if err != nil {
		return nil, errors.Wrap(err, "PathMapper: Error during parsing config")
	}

	return regex, nil
}

func hasQueries(values url.Values, keys []string) bool {
	for _, key := range keys {
		if !values.Has(key) {
			return false
		}
	}
	return true
}
