// SPDX-FileCopyrightText: Copyright 2015-2025 go-swagger maintainers
// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-openapi/loads"
	"github.com/go-openapi/runtime"
	"github.com/go-openapi/runtime/middleware/untyped"
	"github.com/go-openapi/swag/loading"
	"github.com/go-openapi/testify/v2/assert"
	"github.com/go-openapi/testify/v2/require"
)

const (
	splitSpec = `{
			"swagger": "2.0",
			"info": {"title": "split", "version": "1.0.0"},
			"consumes": ["application/json"],
			"produces": ["application/json"],
			"paths": {"/nodes": {"post": {
				"operationId": "addNode",
				"parameters": [{"name": "node", "in": "body", "required": true, "schema": {"$ref": "models.json#/definitions/Node"}}],
				"responses": {"200": {"description": "OK"}}
			}}},
			"definitions": {"Name": {"type": "string", "maxLength": 3}}
		}`
	splitModels = `{"definitions": {"Node": {"type": "object", "properties": {
			"name": {"$ref": "swagger.json#/definitions/Name"},
			"next": {"$ref": "#/definitions/Node"}
		}}}}`
)

// The schema of the body is in another file, next to the spec and not in the current directory.
func TestServe_SplitSpec(t *testing.T) {
	t.Run("on disk", func(t *testing.T) {
		dir := t.TempDir()
		specPath := filepath.Join(dir, "swagger.json")
		require.NoError(t, os.WriteFile(specPath, []byte(splitSpec), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "models.json"), []byte(splitModels), 0o600))

		testSplitSpec(t, specPath)
	})

	t.Run("in memory", func(t *testing.T) {
		files := fstest.MapFS{"swagger.json": {Data: []byte(splitSpec)}, "models.json": {Data: []byte(splitModels)}}

		testSplitSpec(t, "swagger.json", loads.WithDocLoader(func(pth string, _ ...loading.Option) (json.RawMessage, error) {
			return files.ReadFile(filepath.Base(pth))
		}))
	})
}

// The server must not read a schema outside the directory to which the spec is confined.
func TestServe_ConfinedSpec(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	require.NoError(t, os.Mkdir(root, 0o700))
	specPath := filepath.Join(root, "swagger.json")
	outside := strings.ReplaceAll(splitSpec, "models.json", "../models.json")
	require.NoError(t, os.WriteFile(specPath, []byte(outside), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "models.json"), []byte(`{"definitions": {"Node": {"type": "object"}}}`), 0o600))

	open, err := loads.Spec(specPath)
	require.NoError(t, err)
	require.NotPanics(t, func() { Serve(open, newSplitAPI(open)) })

	confined, err := loads.Spec(specPath, loads.WithLoadingOptions(loading.WithRoot(root)))
	require.NoError(t, err)
	// the validator panics when it can't resolve a $ref
	require.Panics(t, func() { Serve(confined, newSplitAPI(confined)) })
}

func newSplitAPI(doc *loads.Document) *untyped.API {
	api := untyped.NewAPI(doc).WithJSONDefaults()
	api.RegisterOperation("post", "/nodes", runtime.OperationHandlerFunc(func(_ any) (any, error) {
		return map[string]any{}, nil
	}))

	return api
}

func testSplitSpec(t *testing.T, specPath string, opts ...loads.LoaderOption) {
	t.Helper()

	original, err := loads.Spec(specPath, opts...)
	require.NoError(t, err)
	expanded, err := original.Expanded() // the recursive $ref remains
	require.NoError(t, err)

	for name, doc := range map[string]*loads.Document{"original": original, "expanded": expanded} {
		t.Run(name, func(t *testing.T) {
			handler := Serve(doc, newSplitAPI(doc))

			for _, tc := range []struct {
				body string
				want int
			}{
				{`{"name": "abc"}`, http.StatusOK},
				{`{"name": "abcd"}`, http.StatusUnprocessableEntity},
				{`{"next": {"next": {"next": {"name": "abc"}}}}`, http.StatusOK},
				{`{"next": {"next": {"next": {"name": "abcd"}}}}`, http.StatusUnprocessableEntity},
			} {
				request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/nodes", strings.NewReader(tc.body))
				request.Header.Set("Content-Type", "application/json")
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request)
				assert.EqualT(t, tc.want, recorder.Code, "%s: %s", tc.body, recorder.Body.String())
			}
		})
	}
}
