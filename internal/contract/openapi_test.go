package contract_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/contract"
)

const minimalSwagger2 = `{
  "swagger": "2.0",
  "info": {"title": "Mini Gitea", "version": "1.0.0"},
  "basePath": "/api/v1",
  "produces": ["application/json"],
  "definitions": {
    "Owner": {
      "type": "object",
      "required": ["id"],
      "properties": {
        "id": {"type": "integer"}
      }
    }
  },
  "paths": {
    "/repos/{owner}/{repo}": {
      "get": {
        "parameters": [
          {"name": "owner", "in": "path", "required": true, "type": "string"},
          {"name": "repo", "in": "path", "required": true, "type": "string"}
        ],
        "responses": {
          "200": {
            "description": "OK",
            "schema": {
              "type": "object",
              "required": ["id", "name", "owner"],
              "properties": {
                "id": {"type": "integer"},
                "name": {"type": "string"},
                "owner": {"$ref": "#/definitions/Owner"},
                "assignee": {"$ref": "#/definitions/Owner"},
                "tags": {"type": "array", "items": {"type": "string"}}
              }
            }
          }
        }
      }
    }
  }
}`

func TestOpenAPISpec_ValidateResponse_PreservesRequiredRefNonNullable(t *testing.T) {
	t.Parallel()

	spec, err := contract.LoadOpenAPIFromSwagger2([]byte(minimalSwagger2))
	require.NoError(t, err)
	assert.Equal(t, 1, spec.PathCount())

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:3000/api/v1/repos/alice/demo", http.NoBody)
	require.NoError(t, err)

	headers := http.Header{"Content-Type": {"application/json; charset=utf-8"}}

	// Optional $ref (`assignee`) and array (`tags`) set to `null` are accepted when required `owner` is populated.
	require.NoError(t, spec.ValidateResponse(
		t.Context(),
		req,
		http.StatusOK,
		headers,
		[]byte(`{"id": 10, "name": "demo", "owner": {"id": 1}, "assignee": null, "tags": null}`),
	))

	// Required $ref (`owner`) sharing the same `#/definitions/Owner` target MUST still reject `null`.
	ownerNullErr := spec.ValidateResponse(
		t.Context(),
		req,
		http.StatusOK,
		headers,
		[]byte(`{"id": 10, "name": "demo", "owner": null, "assignee": null}`),
	)
	require.Error(t, ownerNullErr)
	assert.Contains(t, ownerNullErr.Error(), "not nullable")

	// Required primitive (`id`) set to `null` MUST still be rejected.
	reqNullErr := spec.ValidateResponse(
		t.Context(),
		req,
		http.StatusOK,
		headers,
		[]byte(`{"id": null, "name": "demo", "owner": {"id": 1}}`),
	)
	require.Error(t, reqNullErr)

	// Wrong type inside non-null optional $ref MUST still be rejected.
	nestedTypeErr := spec.ValidateResponse(
		t.Context(),
		req,
		http.StatusOK,
		headers,
		[]byte(`{"id": 10, "name": "demo", "owner": {"id": 1}, "assignee": {"id": "not-an-int"}}`),
	)
	require.Error(t, nestedTypeErr)
	assert.Contains(t, nestedTypeErr.Error(), "openapi response contract violation")
}

func TestOpenAPISpec_ValidateResponse_MatchesMultiSegmentContentsWildcard(t *testing.T) {
	t.Parallel()

	const contentsSpec = `{
	  "swagger": "2.0",
	  "info": {"title": "Contents Wildcard", "version": "1.0.0"},
	  "basePath": "/api/v1",
	  "produces": ["application/json"],
	  "paths": {
	    "/repos/{owner}/{repo}/contents/{filepath}": {
	      "post": {
	        "parameters": [
	          {"name": "owner", "in": "path", "required": true, "type": "string"},
	          {"name": "repo", "in": "path", "required": true, "type": "string"},
	          {"name": "filepath", "in": "path", "required": true, "type": "string"}
	        ],
	        "responses": {
	          "201": {
	            "description": "Created",
	            "schema": {
	              "type": "object",
	              "required": ["path"],
	              "properties": {"path": {"type": "string"}}
	            }
	          }
	        }
	      }
	    }
	  }
	}`

	spec, err := contract.LoadOpenAPIFromSwagger2([]byte(contentsSpec))
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"http://127.0.0.1:3000/api/v1/repos/org/service/contents/internal/service/handler.go",
		http.NoBody,
	)
	require.NoError(t, err)

	require.NoError(t, spec.ValidateResponse(
		t.Context(),
		req,
		http.StatusCreated,
		http.Header{"Content-Type": {"application/json"}},
		[]byte(`{"path":"internal/service/handler.go"}`),
	))

	// Works even when owner/repo names themselves match wildcard section names (`raw`, `contents`).
	trickyReq, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"http://127.0.0.1:3000/api/v1/repos/raw/contents/contents/internal/service/handler.go",
		http.NoBody,
	)
	require.NoError(t, err)

	require.NoError(t, spec.ValidateResponse(
		t.Context(),
		trickyReq,
		http.StatusCreated,
		http.Header{"Content-Type": {"application/json"}},
		[]byte(`{"path":"internal/service/handler.go"}`),
	))
}
