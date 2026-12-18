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
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.gearno.de/kit/log"
	skillspkg "go.probo.inc/probo/packages/skills"
	"gopkg.in/yaml.v3"
)

// mcpServedSkills lists the skills published over MCP. Skills under
// packages/skills/skills that are absent here stay plugin-only.
var mcpServedSkills = []string{"architecture-diagrams"}

const (
	skillsExtensionID = "io.modelcontextprotocol/skills"
	skillsCacheTTL    = 5 * time.Minute
	skillsCacheScope  = "public"
	skillURIScheme    = "skill://"
	skillManifestFile = "SKILL.md"
	directoryMIMEType = "inode/directory"

	methodSkillsList             = "skills/list"
	methodSkillsGet              = "skills/get"
	methodResourcesDirectoryRead = "resources/directory/read"

	jsonRPCInvalidRequestCode = -32600
	jsonRPCInvalidParamsCode  = -32602

	maxSkillsRPCBodyBytes = 64 * 1024
)

type readCloser struct {
	io.Reader
	io.Closer
}

type (
	skillResource struct {
		URI    string `json:"uri"`
		Digest string `json:"digest"`
		Size   int    `json:"size"`
	}

	skillEntry struct {
		URI         string          `json:"uri"`
		Frontmatter map[string]any  `json:"frontmatter"`
		Resources   []skillResource `json:"resources"`
	}

	skillFile struct {
		uri         string
		name        string
		description string
		mimeType    string
		content     []byte
		isText      bool
	}

	skillCatalog struct {
		skills      []skillEntry
		skillsByURI map[string]skillEntry
		files       []skillFile
		directories map[string][]*mcp.Resource
	}

	jsonRPCRequestEnvelope struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}

	jsonRPCErrorObject struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}

	jsonRPCResponseEnvelope struct {
		JSONRPC string              `json:"jsonrpc"`
		ID      json.RawMessage     `json:"id"`
		Result  any                 `json:"result,omitempty"`
		Error   *jsonRPCErrorObject `json:"error,omitempty"`
	}

	listSkillsResult struct {
		ResultType string       `json:"resultType"`
		Skills     []skillEntry `json:"skills"`
		TTLMs      int          `json:"ttlMs"`
		CacheScope string       `json:"cacheScope"`
	}

	getSkillParams struct {
		URI string `json:"uri"`
	}

	getSkillResult struct {
		ResultType string     `json:"resultType"`
		Skill      skillEntry `json:"skill"`
		TTLMs      int        `json:"ttlMs"`
		CacheScope string     `json:"cacheScope"`
	}

	readResourceDirectoryParams struct {
		URI string `json:"uri"`
	}

	readResourceDirectoryResult struct {
		ResultType string          `json:"resultType"`
		Resources  []*mcp.Resource `json:"resources"`
		TTLMs      int             `json:"ttlMs"`
		CacheScope string          `json:"cacheScope"`
	}
)

func mustLoadSkillCatalog() *skillCatalog {
	catalog, err := newSkillCatalog(skillspkg.FS, "skills", mcpServedSkills)
	if err != nil {
		panic(fmt.Errorf("cannot load embedded MCP skills: %w", err))
	}

	return catalog
}

func newSkillCatalog(fsys fs.FS, root string, served []string) (*skillCatalog, error) {
	var skillDirs []string

	err := fs.WalkDir(
		fsys,
		root,
		func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}

			if !d.IsDir() && d.Name() == skillManifestFile {
				dir := path.Dir(p)
				if dir == root {
					return fmt.Errorf("skill %q must live in a named subdirectory", p)
				}

				if slices.Contains(served, path.Base(dir)) {
					skillDirs = append(skillDirs, dir)
				}
			}

			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("cannot walk skills directory: %w", err)
	}

	for _, name := range served {
		if !slices.ContainsFunc(skillDirs, func(dir string) bool { return path.Base(dir) == name }) {
			return nil, fmt.Errorf("mcp served skill %q not found under %q", name, root)
		}
	}

	sort.Strings(skillDirs)

	catalog := &skillCatalog{
		skills:      make([]skillEntry, 0, len(skillDirs)),
		skillsByURI: make(map[string]skillEntry, len(skillDirs)),
		directories: make(map[string][]*mcp.Resource),
	}

	seenFiles := make(map[string]struct{})

	for _, dir := range skillDirs {
		skillPath := strings.TrimPrefix(dir, root+"/")
		manifestPath := path.Join(dir, skillManifestFile)

		rawManifest, err := fs.ReadFile(fsys, manifestPath)
		if err != nil {
			return nil, fmt.Errorf("cannot read %q: %w", manifestPath, err)
		}

		frontmatter, err := parseSkillFrontmatter(rawManifest)
		if err != nil {
			return nil, fmt.Errorf("cannot parse frontmatter in %q: %w", manifestPath, err)
		}

		name, ok := frontmatter["name"].(string)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("skill %q frontmatter missing string name", manifestPath)
		}

		if path.Base(skillPath) != name {
			return nil, fmt.Errorf("skill %q directory name %q does not match frontmatter name %q", manifestPath, path.Base(skillPath), name)
		}

		description, ok := frontmatter["description"].(string)
		if !ok || strings.TrimSpace(description) == "" {
			return nil, fmt.Errorf("skill %q frontmatter missing string description", manifestPath)
		}

		var resources []skillResource

		err = fs.WalkDir(
			fsys,
			dir,
			func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}

				rel := strings.TrimPrefix(p, dir)
				rel = strings.TrimPrefix(rel, "/")

				if d.IsDir() {
					dirURI := skillURIScheme + skillPath
					if rel != "" {
						dirURI = dirURI + "/" + rel
					}

					if _, exists := catalog.directories[dirURI]; !exists {
						catalog.directories[dirURI] = []*mcp.Resource{}
					}

					if rel != "" {
						parentURI := parentSkillURI(dirURI)
						appendUniqueResource(
							catalog.directories,
							parentURI,
							&mcp.Resource{
								URI:      dirURI,
								Name:     d.Name(),
								MIMEType: directoryMIMEType,
							},
						)
					}

					return nil
				}

				raw, err := fs.ReadFile(fsys, p)
				if err != nil {
					return fmt.Errorf("cannot read skill file %q: %w", p, err)
				}

				uri := skillURIScheme + skillPath + "/" + rel
				sum := sha256.Sum256(raw)
				resources = append(
					resources,
					skillResource{
						URI:    uri,
						Digest: "sha256:" + hex.EncodeToString(sum[:]),
						Size:   len(raw),
					},
				)

				mimeType, isText := detectSkillFileMIME(p)
				resName := d.Name()
				resDesc := ""

				if rel == skillManifestFile {
					resName = name
					resDesc = description
				}

				if _, exists := seenFiles[uri]; !exists {
					seenFiles[uri] = struct{}{}
					catalog.files = append(
						catalog.files,
						skillFile{
							uri:         uri,
							name:        resName,
							description: resDesc,
							mimeType:    mimeType,
							content:     raw,
							isText:      isText,
						},
					)
				}

				parentURI := parentSkillURI(uri)
				appendUniqueResource(
					catalog.directories,
					parentURI,
					&mcp.Resource{
						URI:         uri,
						Name:        resName,
						Description: resDesc,
						MIMEType:    mimeType,
					},
				)

				return nil
			},
		)
		if err != nil {
			return nil, fmt.Errorf("cannot walk skill %q: %w", skillPath, err)
		}

		sort.Slice(
			resources,
			func(i, j int) bool { return resources[i].URI < resources[j].URI },
		)

		entry := skillEntry{
			URI:         skillURIScheme + skillPath + "/" + skillManifestFile,
			Frontmatter: frontmatter,
			Resources:   resources,
		}
		catalog.skills = append(catalog.skills, entry)
		catalog.skillsByURI[entry.URI] = entry
	}

	sort.Slice(
		catalog.files,
		func(i, j int) bool { return catalog.files[i].uri < catalog.files[j].uri },
	)

	for _, children := range catalog.directories {
		sort.Slice(
			children,
			func(i, j int) bool { return children[i].URI < children[j].URI },
		)
	}

	return catalog, nil
}

func (c *skillCatalog) registerResources(srv *mcp.Server) {
	for _, f := range c.files {
		file := f
		srv.AddResource(
			&mcp.Resource{
				URI:         file.uri,
				Name:        file.name,
				Description: file.description,
				MIMEType:    file.mimeType,
			},
			func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				contents := &mcp.ResourceContents{
					URI:      file.uri,
					MIMEType: file.mimeType,
				}
				if file.isText {
					contents.Text = string(file.content)
				} else {
					contents.Blob = file.content
				}

				return &mcp.ReadResourceResult{
					Contents: []*mcp.ResourceContents{contents},
				}, nil
			},
		)
	}
}

// wrapHTTPHandler intercepts SEP-2640 extension methods not yet dispatched by
// go-sdk@v1.9.0 and forwards all other traffic to next unchanged.
func (c *skillCatalog) wrapHTTPHandler(next http.Handler, logger *log.Logger) http.Handler {
	ttlMs := int(skillsCacheTTL.Milliseconds())

	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			next.ServeHTTP(w, req)
			return
		}

		origBody := req.Body

		buf, err := io.ReadAll(io.LimitReader(origBody, maxSkillsRPCBodyBytes+1))
		if err != nil {
			req.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(buf), origBody), Closer: origBody}
			next.ServeHTTP(w, req)

			return
		}

		if len(buf) > maxSkillsRPCBodyBytes {
			req.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(buf), origBody), Closer: origBody}
			next.ServeHTTP(w, req)

			return
		}

		req.Body = readCloser{Reader: bytes.NewReader(buf), Closer: origBody}

		trimmed := bytes.TrimSpace(buf)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			next.ServeHTTP(w, req)
			return
		}

		var env jsonRPCRequestEnvelope
		if err := json.Unmarshal(trimmed, &env); err != nil {
			next.ServeHTTP(w, req)
			return
		}

		if env.JSONRPC != "2.0" {
			next.ServeHTTP(w, req)
			return
		}

		switch env.Method {
		case methodSkillsList, methodSkillsGet, methodResourcesDirectoryRead:
		default:
			next.ServeHTTP(w, req)
			return
		}

		idBytes := bytes.TrimSpace(env.ID)
		if len(idBytes) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		ctx := req.Context()

		if !isValidJSONRPCID(idBytes) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(
				jsonRPCResponseEnvelope{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error: &jsonRPCErrorObject{
						Code:    jsonRPCInvalidRequestCode,
						Message: "invalid request: id must be a string or number",
					},
				},
			)

			return
		}

		logger.InfoCtx(
			ctx,
			fmt.Sprintf("mcp %q method started", env.Method),
			log.String("method", env.Method),
		)

		resp := c.handleRPC(env, ttlMs)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if err := json.NewEncoder(w).Encode(resp); err != nil {
			logger.ErrorCtx(
				ctx,
				fmt.Sprintf("mcp %q response encode failed", env.Method),
				log.String("method", env.Method),
				log.Error(err),
			)
		}
	})
}

func (c *skillCatalog) handleRPC(env jsonRPCRequestEnvelope, ttlMs int) jsonRPCResponseEnvelope {
	resp := jsonRPCResponseEnvelope{
		JSONRPC: "2.0",
		ID:      env.ID,
	}

	switch env.Method {
	case methodSkillsList:
		resp.Result = listSkillsResult{
			ResultType: "complete",
			Skills:     c.skills,
			TTLMs:      ttlMs,
			CacheScope: skillsCacheScope,
		}

	case methodSkillsGet:
		var params getSkillParams
		if len(env.Params) == 0 || json.Unmarshal(env.Params, &params) != nil || params.URI == "" {
			resp.Error = &jsonRPCErrorObject{
				Code:    jsonRPCInvalidParamsCode,
				Message: "invalid params: uri is required",
			}

			return resp
		}

		entry, ok := c.skillsByURI[params.URI]
		if !ok {
			resp.Error = &jsonRPCErrorObject{
				Code:    jsonRPCInvalidParamsCode,
				Message: fmt.Sprintf("unknown skill URI: %s", params.URI),
			}

			return resp
		}

		resp.Result = getSkillResult{
			ResultType: "complete",
			Skill:      entry,
			TTLMs:      ttlMs,
			CacheScope: skillsCacheScope,
		}

	case methodResourcesDirectoryRead:
		var params readResourceDirectoryParams
		if len(env.Params) == 0 || json.Unmarshal(env.Params, &params) != nil || params.URI == "" {
			resp.Error = &jsonRPCErrorObject{
				Code:    jsonRPCInvalidParamsCode,
				Message: "invalid params: uri is required",
			}

			return resp
		}

		children, ok := c.directories[params.URI]
		if !ok {
			resp.Error = &jsonRPCErrorObject{
				Code:    jsonRPCInvalidParamsCode,
				Message: fmt.Sprintf("unknown directory URI: %s", params.URI),
			}

			return resp
		}

		resp.Result = readResourceDirectoryResult{
			ResultType: "complete",
			Resources:  children,
			TTLMs:      ttlMs,
			CacheScope: skillsCacheScope,
		}
	}

	return resp
}

func parseSkillFrontmatter(raw []byte) (map[string]any, error) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, fmt.Errorf("missing opening YAML frontmatter delimiter")
	}

	rest := text[len("---\n"):]
	before, _, ok := strings.Cut(rest, "\n---\n")

	var block string
	if ok {
		block = before
	} else if strings.HasSuffix(rest, "\n---") {
		block = rest[:len(rest)-len("\n---")]
	} else {
		return nil, fmt.Errorf("missing closing YAML frontmatter delimiter")
	}

	var fm map[string]any
	if err := yaml.Unmarshal([]byte(block), &fm); err != nil {
		return nil, fmt.Errorf("cannot unmarshal YAML frontmatter: %w", err)
	}

	if fm == nil {
		return nil, fmt.Errorf("empty YAML frontmatter")
	}

	return fm, nil
}

func detectSkillFileMIME(p string) (string, bool) {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return "text/markdown", true
	case ".txt":
		return "text/plain", true
	case ".json":
		return "application/json", true
	case ".yaml", ".yml":
		return "application/yaml", true
	}

	if m := mime.TypeByExtension(path.Ext(p)); m != "" {
		return m, strings.HasPrefix(m, "text/")
	}

	return "application/octet-stream", false
}

func parentSkillURI(uri string) string {
	trimmed := strings.TrimPrefix(uri, skillURIScheme)

	idx := strings.LastIndex(trimmed, "/")
	if idx < 0 {
		return uri
	}

	return skillURIScheme + trimmed[:idx]
}

func isValidJSONRPCID(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}

	switch raw[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	default:
		return false
	}
}

func appendUniqueResource(dirs map[string][]*mcp.Resource, parentURI string, res *mcp.Resource) {
	for _, existing := range dirs[parentURI] {
		if existing.URI == res.URI {
			return
		}
	}

	dirs[parentURI] = append(dirs[parentURI], res)
}
