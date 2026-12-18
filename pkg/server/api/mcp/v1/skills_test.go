// Copyright (c) 2026 Probo Inc <hello@probo.com>.
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package mcp_v1

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.gearno.de/kit/log"
)

func TestMustLoadSkillCatalog_ArchitectureDiagrams(t *testing.T) {
	t.Parallel()

	catalog := mustLoadSkillCatalog()
	require.Len(t, catalog.skills, 1)

	skill := catalog.skills[0]
	assert.Equal(t, "skill://architecture-diagrams/SKILL.md", skill.URI)
	assert.Equal(t, "architecture-diagrams", skill.Frontmatter["name"])
	assert.Contains(t, skill.Frontmatter["description"], "Mermaid")
	require.Len(t, skill.Resources, 2)

	assert.Equal(t, "skill://architecture-diagrams/SKILL.md", skill.Resources[0].URI)
	assert.Equal(t, "skill://architecture-diagrams/references/diagram-templates.md", skill.Resources[1].URI)

	for _, res := range skill.Resources {
		assert.True(t, len(res.Digest) == len("sha256:")+64, "digest format: %s", res.Digest)
		assert.Greater(t, res.Size, 0)
	}
}

func TestSkillCatalog_ResourcesReadAndDigestMatch(t *testing.T) {
	t.Parallel()

	catalog := mustLoadSkillCatalog()

	capabilities := &mcp.ServerCapabilities{
		Resources: &mcp.ResourceCapabilities{ListChanged: false},
	}
	capabilities.AddExtension(
		skillsExtensionID,
		map[string]any{"directoryRead": true},
	)

	srv := mcp.NewServer(
		&mcp.Implementation{Name: "test", Version: "v0"},
		&mcp.ServerOptions{Capabilities: capabilities},
	)
	catalog.registerResources(srv)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()

	serverSession, err := srv.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)

	defer func() { _ = serverSession.Close() }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)

	defer func() { _ = clientSession.Close() }()

	listed, err := clientSession.ListResources(ctx, &mcp.ListResourcesParams{})
	require.NoError(t, err)
	require.Len(t, listed.Resources, 2)

	skill := catalog.skills[0]
	for _, entry := range skill.Resources {
		readRes, err := clientSession.ReadResource(ctx, &mcp.ReadResourceParams{URI: entry.URI})
		require.NoError(t, err)
		require.Len(t, readRes.Contents, 1)

		content := readRes.Contents[0]
		assert.Equal(t, entry.URI, content.URI)
		assert.Equal(t, "text/markdown", content.MIMEType)

		raw := []byte(content.Text)
		sum := sha256.Sum256(raw)
		assert.Equal(t, entry.Size, len(raw))
		assert.Equal(t, entry.Digest, "sha256:"+hex.EncodeToString(sum[:]))
	}
}

func TestSkillCatalog_HTTPExtensionMethods(t *testing.T) {
	t.Parallel()

	catalog := mustLoadSkillCatalog()
	logger := log.NewLogger()

	var forwarded bool

	next := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		forwarded = true

		w.WriteHeader(http.StatusAccepted)
	})
	handler := catalog.wrapHTTPHandler(next, logger)

	callRPC := func(t *testing.T, payload map[string]any) map[string]any {
		t.Helper()

		body, err := json.Marshal(payload)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")

		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var out map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))

		return out
	}

	t.Run("skills/list", func(t *testing.T) {
		out := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "skills/list",
				"params":  map[string]any{},
			},
		)
		result := out["result"].(map[string]any)
		assert.Equal(t, "complete", result["resultType"])
		assert.Equal(t, "public", result["cacheScope"])
		assert.Equal(t, float64(300000), result["ttlMs"])
		skills := result["skills"].([]any)
		require.Len(t, skills, 1)
	})

	t.Run("skills/get found", func(t *testing.T) {
		out := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"method":  "skills/get",
				"params":  map[string]any{"uri": "skill://architecture-diagrams/SKILL.md"},
			},
		)
		result := out["result"].(map[string]any)
		assert.Equal(t, "complete", result["resultType"])
		skill := result["skill"].(map[string]any)
		assert.Equal(t, "skill://architecture-diagrams/SKILL.md", skill["uri"])
	})

	t.Run("skills/get unknown returns -32602", func(t *testing.T) {
		out := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      3,
				"method":  "skills/get",
				"params":  map[string]any{"uri": "skill://does-not-exist/SKILL.md"},
			},
		)
		errObj := out["error"].(map[string]any)
		assert.Equal(t, float64(-32602), errObj["code"])
	})

	t.Run("resources/directory/read root and subdirectory", func(t *testing.T) {
		out := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      4,
				"method":  "resources/directory/read",
				"params":  map[string]any{"uri": "skill://architecture-diagrams"},
			},
		)
		result := out["result"].(map[string]any)
		resources := result["resources"].([]any)
		require.Len(t, resources, 2)

		first := resources[0].(map[string]any)
		second := resources[1].(map[string]any)

		assert.Equal(t, "skill://architecture-diagrams/SKILL.md", first["uri"])
		assert.Equal(t, "text/markdown", first["mimeType"])
		assert.Equal(t, "skill://architecture-diagrams/references", second["uri"])
		assert.Equal(t, "inode/directory", second["mimeType"])

		subOut := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      5,
				"method":  "resources/directory/read",
				"params":  map[string]any{"uri": "skill://architecture-diagrams/references"},
			},
		)
		subResources := subOut["result"].(map[string]any)["resources"].([]any)
		require.Len(t, subResources, 1)
		assert.Equal(t, "skill://architecture-diagrams/references/diagram-templates.md", subResources[0].(map[string]any)["uri"])
	})

	t.Run("resources/directory/read on file returns -32602", func(t *testing.T) {
		out := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      6,
				"method":  "resources/directory/read",
				"params":  map[string]any{"uri": "skill://architecture-diagrams/SKILL.md"},
			},
		)
		errObj := out["error"].(map[string]any)
		assert.Equal(t, float64(-32602), errObj["code"])
	})

	t.Run("non-skill method forwards to next", func(t *testing.T) {
		forwarded = false
		body, err := json.Marshal(
			map[string]any{
				"jsonrpc": "2.0",
				"id":      7,
				"method":  "tools/list",
				"params":  map[string]any{},
			},
		)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		assert.True(t, forwarded)
		assert.Equal(t, http.StatusAccepted, rec.Code)
	})

	t.Run("notification without id returns 202 with empty body", func(t *testing.T) {
		forwarded = false
		body, err := json.Marshal(
			map[string]any{
				"jsonrpc": "2.0",
				"method":  "skills/list",
				"params":  map[string]any{},
			},
		)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		assert.False(t, forwarded)
		assert.Equal(t, http.StatusAccepted, rec.Code)
		assert.Empty(t, rec.Body.Bytes())
	})

	t.Run("null id returns -32600 invalid request", func(t *testing.T) {
		out := callRPC(
			t,
			map[string]any{
				"jsonrpc": "2.0",
				"id":      nil,
				"method":  "skills/list",
				"params":  map[string]any{},
			},
		)
		errObj := out["error"].(map[string]any)
		assert.Equal(t, float64(-32600), errObj["code"])
	})

	t.Run("non-2.0 jsonrpc version forwards to next", func(t *testing.T) {
		forwarded = false
		body, err := json.Marshal(
			map[string]any{
				"jsonrpc": "1.0",
				"id":      8,
				"method":  "skills/list",
				"params":  map[string]any{},
			},
		)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		assert.True(t, forwarded)
		assert.Equal(t, http.StatusAccepted, rec.Code)
	})

	t.Run("oversized body forwards intact without full buffering", func(t *testing.T) {
		payload := strings.Repeat("x", maxSkillsRPCBodyBytes+1024)

		var gotBody string

		streamingHandler := catalog.wrapHTTPHandler(
			http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				b, err := io.ReadAll(req.Body)
				require.NoError(t, err)

				gotBody = string(b)

				w.WriteHeader(http.StatusAccepted)
			}),
			logger,
		)

		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(payload))
		rec := httptest.NewRecorder()
		streamingHandler.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusAccepted, rec.Code)
		assert.Equal(t, len(payload), len(gotBody))
		assert.Equal(t, payload, gotBody)
	})
}

func TestNewSkillCatalog_ValidationErrors(t *testing.T) {
	t.Parallel()

	t.Run("mismatched directory name", func(t *testing.T) {
		t.Parallel()

		fsys := fstest.MapFS{
			"skills/wrong-dir/SKILL.md": &fstest.MapFile{
				Data: []byte("---\nname: right-name\ndescription: test\n---\n# Test\n"),
			},
		}
		_, err := newSkillCatalog(fsys, "skills", []string{"wrong-dir"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not match frontmatter name")
	})

	t.Run("missing frontmatter", func(t *testing.T) {
		t.Parallel()

		fsys := fstest.MapFS{
			"skills/no-fm/SKILL.md": &fstest.MapFile{
				Data: []byte("# No frontmatter\n"),
			},
		}
		_, err := newSkillCatalog(fsys, "skills", []string{"no-fm"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "frontmatter")
	})

	t.Run("only served skills are published", func(t *testing.T) {
		t.Parallel()

		fsys := fstest.MapFS{
			"skills/served/SKILL.md": &fstest.MapFile{
				Data: []byte("---\nname: served\ndescription: published over MCP\n---\n# Served\n"),
			},
			"skills/plugin-only/SKILL.md": &fstest.MapFile{
				Data: []byte("---\nname: plugin-only\ndescription: not published over MCP\n---\n# Plugin\n"),
			},
		}
		catalog, err := newSkillCatalog(fsys, "skills", []string{"served"})
		require.NoError(t, err)
		require.Len(t, catalog.skills, 1)
		assert.Equal(t, "skill://served/SKILL.md", catalog.skills[0].URI)
		assert.NotContains(t, catalog.skillsByURI, "skill://plugin-only/SKILL.md")
	})

	t.Run("served skill missing from skills directory", func(t *testing.T) {
		t.Parallel()

		fsys := fstest.MapFS{
			"skills/other/SKILL.md": &fstest.MapFile{
				Data: []byte("---\nname: other\ndescription: test\n---\n# Other\n"),
			},
		}
		_, err := newSkillCatalog(fsys, "skills", []string{"architecture-diagrams"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})
}
