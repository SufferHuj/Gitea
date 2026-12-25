package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
)

// OpenAPISpec holds a converted OpenAPI 3.0 document and thread-safe route matcher
// built from Gitea's live Swagger 2.0 specification (`/swagger.v1.json`).
type OpenAPISpec struct {
	doc    *openapi3.T
	router routers.Router
}

// FetchOpenAPI downloads `/swagger.v1.json` from baseURL and converts it to an OpenAPI 3 router.
func FetchOpenAPI(ctx context.Context, httpClient *http.Client, baseURL string) (*OpenAPISpec, error) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/swagger.v1.json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build swagger request: %w", err)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch swagger spec: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read swagger body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d from %s", resp.StatusCode, endpoint)
	}
	return LoadOpenAPIFromSwagger2(raw)
}

// LoadOpenAPIFromSwagger2 converts raw Swagger 2.0 JSON bytes into a routable OpenAPI 3.0 spec.
// Because Swagger 2.0 has no `nullable` keyword while Go servers serialize nil pointers/slices as JSON `null`,
// non-required object properties are marked nullable during conversion while keeping strict type, enum,
// format, and required-field checks intact.
func LoadOpenAPIFromSwagger2(raw []byte) (*OpenAPISpec, error) {
	var docV2 openapi2.T
	if err := json.Unmarshal(raw, &docV2); err != nil {
		return nil, fmt.Errorf("decode swagger 2.0 json: %w", err)
	}

	docV3, err := openapi2conv.ToV3(&docV2)
	if err != nil {
		return nil, fmt.Errorf("convert swagger 2.0 -> openapi 3.0: %w", err)
	}

	relaxSwagger2OptionalNullability(docV3)

	basePath := strings.TrimSpace(docV2.BasePath)
	if basePath == "" {
		basePath = "/"
	}
	// Normalize Servers to path-only prefix so gorillamux matches requests against any local/CI host:port.
	docV3.Servers = openapi3.Servers{{URL: basePath}}

	router, err := gorillamux.NewRouter(docV3)
	if err != nil {
		return nil, fmt.Errorf("construct openapi router: %w", err)
	}

	return &OpenAPISpec{
		doc:    docV3,
		router: router,
	}, nil
}

// PathCount returns the number of API paths loaded into the converted OpenAPI 3 document.
func (s *OpenAPISpec) PathCount() int {
	if s == nil || s.doc == nil || s.doc.Paths == nil {
		return 0
	}
	return s.doc.Paths.Len()
}

// ValidateResponse matches req against the OpenAPI router and validates statusCode, headers, and respBody
// against the operation's declared response schema.
func (s *OpenAPISpec) ValidateResponse(
	ctx context.Context,
	req *http.Request,
	statusCode int,
	respHeader http.Header,
	respBody []byte,
) error {
	if s == nil || s.router == nil {
		return fmt.Errorf("openapi spec is nil")
	}

	matchReq := req
	route, pathParams, err := s.router.FindRoute(matchReq)
	if err != nil {
		if collapsed := collapseWildcardPathForRouter(req); collapsed != nil {
			if r2, pp2, err2 := s.router.FindRoute(collapsed); err2 == nil {
				matchReq = collapsed
				route = r2
				pathParams = pp2
				err = nil
			}
		}
	}
	if err != nil {
		return fmt.Errorf("openapi route %s %s not found: %w", req.Method, req.URL.Path, err)
	}

	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request:    matchReq,
			PathParams: pathParams,
			Route:      route,
			Options: &openapi3filter.Options{
				ExcludeRequestBody: true,
				MultiError:         true,
			},
		},
		Status: statusCode,
		Header: respHeader,
		Body:   io.NopCloser(bytes.NewReader(respBody)),
		Options: &openapi3filter.Options{
			ExcludeRequestBody: true,
			MultiError:         true,
		},
	}

	if err := openapi3filter.ValidateResponse(ctx, input); err != nil {
		return fmt.Errorf("openapi response contract violation (%s %s -> %d): %w",
			req.Method, req.URL.Path, statusCode, err)
	}
	return nil
}

func relaxSwagger2OptionalNullability(doc *openapi3.T) {
	if doc == nil {
		return
	}
	visited := make(map[*openapi3.Schema]struct{})

	for _, ref := range doc.Components.Schemas {
		if ref != nil && ref.Value != nil {
			relaxSchema(ref.Value, visited)
		}
	}
	for _, respRef := range doc.Components.Responses {
		if respRef != nil && respRef.Value != nil {
			for _, mediaType := range respRef.Value.Content {
				if mediaType != nil && mediaType.Schema != nil && mediaType.Schema.Value != nil {
					relaxSchema(mediaType.Schema.Value, visited)
				}
			}
		}
	}
	if doc.Paths != nil {
		for _, pathItem := range doc.Paths.Map() {
			if pathItem == nil {
				continue
			}
			for _, op := range pathItem.Operations() {
				if op == nil || op.Responses == nil {
					continue
				}
				for _, respRef := range op.Responses.Map() {
					if respRef == nil || respRef.Value == nil {
						continue
					}
					for _, mediaType := range respRef.Value.Content {
						if mediaType != nil && mediaType.Schema != nil && mediaType.Schema.Value != nil {
							relaxSchema(mediaType.Schema.Value, visited)
						}
					}
				}
			}
		}
	}
}

func relaxSchema(s *openapi3.Schema, visited map[*openapi3.Schema]struct{}) {
	if s == nil {
		return
	}
	if _, seen := visited[s]; seen {
		return
	}
	visited[s] = struct{}{}

	requiredSet := make(map[string]struct{}, len(s.Required))
	for _, reqField := range s.Required {
		requiredSet[reqField] = struct{}{}
	}

	for propName, propRef := range s.Properties {
		if propRef == nil || propRef.Value == nil {
			continue
		}
		relaxSchema(propRef.Value, visited)
		if _, isRequired := requiredSet[propName]; isRequired {
			continue
		}
		if propRef.Ref != "" {
			// Avoid mutating shared component $ref targets so required $ref fields
			// and top-level endpoint schemas preserve Nullable=false.
			copied := *propRef.Value
			copied.Nullable = true
			s.Properties[propName] = &openapi3.SchemaRef{Value: &copied}
		} else {
			propRef.Value.Nullable = true
		}
	}

	if s.Items != nil && s.Items.Value != nil {
		relaxSchema(s.Items.Value, visited)
	}
	if s.AdditionalProperties.Schema != nil && s.AdditionalProperties.Schema.Value != nil {
		relaxSchema(s.AdditionalProperties.Schema.Value, visited)
	}
}

// collapseWildcardPathForRouter encodes multi-segment wildcard tails (such as Gitea's
// `/api/v1/repos/{owner}/{repo}/contents/{filepath}` when filepath contains `/`) into a single
// URL-encoded path segment so gorilla/mux matches `{filepath}` without misinterpreting owner/repo names.
func collapseWildcardPathForRouter(req *http.Request) *http.Request {
	if req == nil || req.URL == nil {
		return nil
	}
	const reposPrefix = "/api/v1/repos/"
	if !strings.HasPrefix(req.URL.Path, reposPrefix) {
		return nil
	}

	// Expected layout after `/api/v1/repos/`: `<owner>/<repo>/<section>/<tail...>`
	parts := strings.SplitN(strings.TrimPrefix(req.URL.Path, reposPrefix), "/", 4)
	if len(parts) < 4 {
		return nil
	}
	ownerSeg, repoSeg, section, tail := parts[0], parts[1], parts[2], parts[3]
	switch section {
	case "contents", "raw", "media":
	default:
		return nil
	}
	if !strings.Contains(tail, "/") {
		return nil
	}

	head := reposPrefix + ownerSeg + "/" + repoSeg + "/" + section + "/"
	cloned := req.Clone(req.Context())
	u := *req.URL
	u.RawPath = head + url.PathEscape(tail)
	cloned.URL = &u
	return cloned
}
