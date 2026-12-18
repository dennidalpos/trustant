// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	ragDataDirName      = "rag"
	ragCollectionPrefix = "trustant_rag_"
	ragChunkChars       = 1000
	ragChunkOverlap     = 150
	ragMaxExtractedText = 16 << 20
	ragMilvusBatchSize  = 128
)

var ragHTTPClient = &http.Client{Timeout: 5 * time.Minute}

type ragSearchResult struct {
	Document string  `json:"document"`
	Filename string  `json:"filename"`
	Chunk    int64   `json:"chunk"`
	Text     string  `json:"text"`
	Score    float64 `json:"score"`
}

type ragAppContextKey struct{}

func ragDataPath(app string) string {
	if !namePattern.MatchString(app) {
		return ""
	}
	return filepath.Join(WorkspaceDir, ragDataDirName, app)
}

func ragCollectionName(app string) string {
	sum := sha256.Sum256([]byte(app))
	return ragCollectionPrefix + hex.EncodeToString(sum[:8])
}

func ensurePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("private RAG storage path is not a regular directory")
	}
	if info.Mode().Perm() != 0700 {
		if err := os.Chmod(path, 0700); err != nil {
			return err
		}
	}
	return nil
}

func ensureRAGDataDir(app string) (string, error) {
	path := ragDataPath(app)
	if path == "" || strings.TrimSpace(WorkspaceDir) == "" {
		return "", fmt.Errorf("invalid app storage path")
	}
	root := filepath.Join(WorkspaceDir, ragDataDirName)
	if err := ensurePrivateDirectory(root); err != nil {
		return "", fmt.Errorf("prepare private RAG storage: %w", err)
	}
	if err := ensurePrivateDirectory(path); err != nil {
		return "", fmt.Errorf("prepare app RAG storage: %w", err)
	}
	originals := filepath.Join(path, "originals")
	if err := ensurePrivateDirectory(originals); err != nil {
		return "", fmt.Errorf("prepare private originals: %w", err)
	}
	return path, nil
}

func existingRAGDataDir(app string) (string, bool, error) {
	path := ragDataPath(app)
	if path == "" {
		return "", false, fmt.Errorf("invalid app storage path")
	}
	root := filepath.Join(WorkspaceDir, ragDataDirName)
	for _, candidate := range []string{root, path} {
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return path, false, nil
		}
		if err != nil {
			return "", false, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("RAG storage path is not a regular directory")
		}
	}
	return path, true, nil
}

func storeRAGOriginal(app, documentID, sourcePath string) error {
	appDir, err := ensureRAGDataDir(app)
	if err != nil {
		return err
	}
	destination := filepath.Join(appDir, "originals", documentID+".bin")
	if info, err := os.Lstat(destination); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("existing RAG document is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	source, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer source.Close()
	tmp, err := os.CreateTemp(filepath.Join(appDir, "originals"), ".upload-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, source); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destination); err != nil {
		if info, statErr := os.Lstat(destination); statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		return err
	}
	return nil
}

func setRAGCollectionPending(app string) error {
	appDir, err := ensureRAGDataDir(app)
	if err != nil {
		return err
	}
	path := filepath.Join(appDir, "collection-pending")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString("milvus collection may exist\n"); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.ensureApp(app).RAGCollectionMayExist = true
		return nil
	})
}

func ragCollectionMayExist(appDir string) (bool, error) {
	info, err := os.Lstat(filepath.Join(appDir, "collection-pending"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("RAG collection marker is not a regular file")
	}
	return true, nil
}

func normalizeTikaEndpoint() (string, error) {
	value := strings.TrimSpace(os.Getenv("TRUSTANT_TIKA_URL"))
	if value == "" {
		value = "http://tika:9998/tika"
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("TRUSTANT_TIKA_URL must be an http or https URL")
	}
	return u.String(), nil
}

func extractRAGText(ctx context.Context, path, contentType string) (string, error) {
	endpoint, err := normalizeTikaEndpoint()
	if err != nil {
		return "", err
	}
	document, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open uploaded document: %w", err)
	}
	defer document.Close()
	info, err := document.Stat()
	if err != nil {
		return "", fmt.Errorf("inspect uploaded document: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, document)
	if err != nil {
		return "", err
	}
	request.ContentLength = info.Size()
	request.Header.Set("Accept", "text/plain")
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := ragHTTPClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("Tika extraction request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("Tika extraction returned HTTP %d", response.StatusCode)
	}
	text, err := io.ReadAll(io.LimitReader(response.Body, ragMaxExtractedText+1))
	if err != nil {
		return "", fmt.Errorf("read Tika response: %w", err)
	}
	if len(text) > ragMaxExtractedText {
		return "", fmt.Errorf("extracted document text exceeds %d MiB", ragMaxExtractedText>>20)
	}
	if strings.TrimSpace(string(text)) == "" {
		return "", fmt.Errorf("document contains no extractable text")
	}
	return string(text), nil
}

func chunkRAGText(text string) []string {
	runes := []rune(text)
	var chunks []string
	for start := 0; start < len(runes); {
		end := start + ragChunkChars
		if end > len(runes) {
			end = len(runes)
		}
		if end < len(runes) {
			for boundary := end; boundary > start+ragChunkChars*3/4; boundary-- {
				if runes[boundary-1] == ' ' || runes[boundary-1] == '\n' || runes[boundary-1] == '\t' {
					end = boundary
					break
				}
			}
		}
		chunk := strings.TrimSpace(string(runes[start:end]))
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		if end >= len(runes) {
			break
		}
		start = end - ragChunkOverlap
		if start < 0 {
			start = end
		}
	}
	return chunks
}

type ragMilvus struct {
	baseURL string
	token   string
	dbName  string
}

func newRAGMilvus(cfg *opsConfig) (*ragMilvus, error) {
	if cfg == nil || strings.TrimSpace(cfg.Milvus.Host) == "" || strings.TrimSpace(cfg.Milvus.Token) == "" {
		return nil, fmt.Errorf("this app has no Milvus service configured")
	}
	host := strings.TrimSpace(cfg.Milvus.Host)
	if !strings.Contains(host, "://") {
		host = "http://" + host
	}
	u, err := url.Parse(host)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid Milvus service endpoint")
	}
	if u.Port() == "" {
		if cfg.Milvus.Port <= 0 {
			return nil, fmt.Errorf("invalid Milvus service port")
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(cfg.Milvus.Port))
	}
	return &ragMilvus{baseURL: strings.TrimRight(u.String(), "/"), token: cfg.Milvus.Token, dbName: strings.TrimSpace(cfg.Milvus.DB.Name)}, nil
}

type milvusEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (m *ragMilvus) request(ctx context.Context, path string, payload map[string]any) (json.RawMessage, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+m.token)
	response, err := ragHTTPClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("Milvus request %s failed: %w", path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("read Milvus response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("Milvus request %s returned HTTP %d", path, response.StatusCode)
	}
	var envelope milvusEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("invalid Milvus response for %s", path)
	}
	if envelope.Code != 0 {
		return nil, fmt.Errorf("Milvus request %s failed with code %d: %s", path, envelope.Code, envelope.Message)
	}
	return envelope.Data, nil
}

func (m *ragMilvus) withDatabase(payload map[string]any) map[string]any {
	if m.dbName != "" {
		payload["dbName"] = m.dbName
	}
	return payload
}

func (m *ragMilvus) hasCollection(ctx context.Context, collection string) (bool, error) {
	data, err := m.request(ctx, "/v2/vectordb/collections/has", m.withDatabase(map[string]any{"collectionName": collection}))
	if err != nil {
		return false, err
	}
	var result struct {
		Has bool `json:"has"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return false, fmt.Errorf("invalid Milvus collection status")
	}
	return result.Has, nil
}

func (m *ragMilvus) ensureCollection(ctx context.Context, collection string) error {
	exists, err := m.hasCollection(ctx, collection)
	if err != nil || exists {
		return err
	}
	payload := map[string]any{
		"collectionName": collection,
		"schema": map[string]any{
			"autoID": true,
			"fields": []map[string]any{
				{"fieldName": "id", "dataType": "Int64", "isPrimary": true},
				{"fieldName": "doc_id", "dataType": "VarChar", "elementTypeParams": map[string]any{"max_length": 64}},
				{"fieldName": "filename", "dataType": "VarChar", "elementTypeParams": map[string]any{"max_length": 512}},
				{"fieldName": "chunk", "dataType": "Int64"},
				{"fieldName": "text", "dataType": "VarChar", "elementTypeParams": map[string]any{"max_length": 8192, "enable_analyzer": true}},
				{"fieldName": "sparse", "dataType": "SparseFloatVector"},
			},
			"functions": []map[string]any{{"name": "text_bm25", "type": "BM25", "inputFieldNames": []string{"text"}, "outputFieldNames": []string{"sparse"}}},
		},
		"indexParams": []map[string]any{{"fieldName": "sparse", "indexType": "SPARSE_INVERTED_INDEX", "metricType": "BM25"}},
	}
	_, err = m.request(ctx, "/v2/vectordb/collections/create", m.withDatabase(payload))
	return err
}

func (m *ragMilvus) loadCollection(ctx context.Context, collection string) error {
	_, err := m.request(ctx, "/v2/vectordb/collections/load", m.withDatabase(map[string]any{"collectionName": collection}))
	return err
}

func (m *ragMilvus) dropCollection(ctx context.Context, collection string) error {
	exists, err := m.hasCollection(ctx, collection)
	if err != nil || !exists {
		return err
	}
	_, err = m.request(ctx, "/v2/vectordb/collections/drop", m.withDatabase(map[string]any{"collectionName": collection}))
	return err
}

func (m *ragMilvus) deleteDocument(ctx context.Context, collection, documentID string) error {
	_, err := m.request(ctx, "/v2/vectordb/entities/delete", m.withDatabase(map[string]any{
		"collectionName": collection,
		"filter":         fmt.Sprintf(`doc_id == "%s"`, documentID),
	}))
	return err
}

func (m *ragMilvus) indexDocument(ctx context.Context, collection, documentID, filename string, chunks []string) error {
	if err := m.ensureCollection(ctx, collection); err != nil {
		return err
	}
	if err := m.deleteDocument(ctx, collection, documentID); err != nil {
		return err
	}
	for start := 0; start < len(chunks); start += ragMilvusBatchSize {
		end := start + ragMilvusBatchSize
		if end > len(chunks) {
			end = len(chunks)
		}
		rows := make([]map[string]any, 0, end-start)
		for i, chunk := range chunks[start:end] {
			rows = append(rows, map[string]any{
				"doc_id":   documentID,
				"filename": filename,
				"chunk":    int64(start + i),
				"text":     chunk,
			})
		}
		if _, err := m.request(ctx, "/v2/vectordb/entities/insert", m.withDatabase(map[string]any{
			"collectionName": collection,
			"data":           rows,
		})); err != nil {
			return err
		}
	}
	return nil
}

func (m *ragMilvus) search(ctx context.Context, collection, question string, limit int) ([]ragSearchResult, error) {
	exists, err := m.hasCollection(ctx, collection)
	if err != nil || !exists {
		return nil, err
	}
	if err := m.loadCollection(ctx, collection); err != nil {
		return nil, err
	}
	data, err := m.request(ctx, "/v2/vectordb/entities/search", m.withDatabase(map[string]any{
		"collectionName": collection,
		"data":           []string{question},
		"annsField":      "sparse",
		"limit":          limit,
		"outputFields":   []string{"doc_id", "filename", "chunk", "text"},
		"searchParams":   map[string]any{"metric_type": "BM25", "params": map[string]any{}},
	}))
	if err != nil {
		return nil, err
	}
	type hit struct {
		Distance float64 `json:"distance"`
		Score    float64 `json:"score"`
		Document string  `json:"doc_id"`
		Filename string  `json:"filename"`
		Chunk    int64   `json:"chunk"`
		Text     string  `json:"text"`
		Entity   struct {
			Document string `json:"doc_id"`
			Filename string `json:"filename"`
			Chunk    int64  `json:"chunk"`
			Text     string `json:"text"`
		} `json:"entity"`
	}
	var hits []hit
	if err := json.Unmarshal(data, &hits); err != nil {
		var groups [][]hit
		if nestedErr := json.Unmarshal(data, &groups); nestedErr != nil || len(groups) == 0 {
			return nil, fmt.Errorf("invalid Milvus search results")
		}
		hits = groups[0]
	}
	results := make([]ragSearchResult, 0, len(hits))
	for _, result := range hits {
		score := result.Distance
		if score == 0 {
			score = result.Score
		}
		document, filename, chunk, text := result.Document, result.Filename, result.Chunk, result.Text
		if document == "" {
			document = result.Entity.Document
		}
		if filename == "" {
			filename = result.Entity.Filename
		}
		if chunk == 0 {
			chunk = result.Entity.Chunk
		}
		if text == "" {
			text = result.Entity.Text
		}
		results = append(results, ragSearchResult{
			Document: document,
			Filename: filename,
			Chunk:    chunk,
			Text:     text,
			Score:    score,
		})
	}
	return results, nil
}

func withRAGMilvus(ctx context.Context, app string, operation string, run func(context.Context, *ragMilvus) error) error {
	watcher, err := pauseForLogin(operation, app)
	if err != nil {
		return err
	}
	if !developmentSessionActive(app) {
		if err := opsLoginForApp(app, false); err != nil {
			watcher.resume()
			// The CLI can echo service credentials in its diagnostic output; never
			// forward that output to the app or its browser.
			return errors.New("could not open this app's OpenServerless service session")
		}
	}
	defer watcher.resume()
	serviceConfig, err := loadOpsConfig()
	if err != nil {
		return fmt.Errorf("load this app's service configuration: %w", err)
	}
	milvus, err := newRAGMilvus(serviceConfig)
	if err != nil {
		return err
	}
	return run(ctx, milvus)
}

func indexRAGUpload(parent context.Context, app, filename, contentType, documentID, originalPath string) (int, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	extracted, err := extractRAGText(ctx, originalPath, contentType)
	if err != nil {
		return 0, err
	}
	chunks := chunkRAGText(extracted)
	if len(chunks) == 0 {
		return 0, fmt.Errorf("document contains no indexable text")
	}
	err = withRAGMilvus(ctx, app, "index RAG upload for "+app, func(ctx context.Context, milvus *ragMilvus) error {
		if err := setRAGCollectionPending(app); err != nil {
			return err
		}
		return milvus.indexDocument(ctx, ragCollectionName(app), documentID, filename, chunks)
	})
	if err != nil {
		return 0, err
	}
	return len(chunks), nil
}

func handleRAGConfig(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/rag/config/")
	if name == "" || !namePattern.MatchString(name) {
		writeJSONError(w, http.StatusBadRequest, "Invalid app name")
		return
	}
	workspacePath := filepath.Join(WorkspaceDir, "workspace", name)
	if _, err := os.Stat(workspacePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, "Application not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Could not inspect the application")
		return
	}
	switch r.Method {
	case http.MethodGet:
		cfg, err := loadTrustantConfig()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "Failed to load application configuration")
			return
		}
		app := cfg.Apps[name]
		writeJSON(w, map[string]bool{"enabled": app != nil && app.RAGEnabled})
	case http.MethodPost:
		var request struct {
			Enabled bool `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid JSON")
			return
		}
		unlock := lockRuntimeLifecycle("save RAG settings for " + name)
		defer unlock()
		if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
			cfg.ensureApp(name).RAGEnabled = request.Enabled
			return nil
		}); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "Failed to save RAG settings")
			return
		}
		writeJSON(w, map[string]bool{"enabled": request.Enabled})
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

func handleRAGSearch(app string, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	cfg, err := loadTrustantConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to load RAG settings")
		return
	}
	if cfg.Apps[app] == nil || !cfg.Apps[app].RAGEnabled {
		writeJSONError(w, http.StatusConflict, "Document retrieval is disabled for this app")
		return
	}
	var request struct {
		Question string `json:"question"`
		Limit    int    `json:"limit"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	request.Question = strings.TrimSpace(request.Question)
	if request.Question == "" || len([]rune(request.Question)) > 4000 {
		writeJSONError(w, http.StatusBadRequest, "Question must contain 1 to 4000 characters")
		return
	}
	if request.Limit <= 0 {
		request.Limit = 4
	}
	if request.Limit > 8 {
		request.Limit = 8
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	unlock := lockRuntimeLifecycle("search RAG documents for " + app)
	defer unlock()
	currentConfig, err := loadTrustantConfig()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to load RAG settings")
		return
	}
	if currentConfig.Apps[app] == nil || !currentConfig.Apps[app].RAGEnabled {
		writeJSONError(w, http.StatusConflict, "Document retrieval is disabled for this app")
		return
	}
	if !currentConfig.Apps[app].RAGCollectionMayExist {
		writeJSON(w, map[string]any{"results": []ragSearchResult{}})
		return
	}
	var results []ragSearchResult
	err = withRAGMilvus(ctx, app, "search RAG documents for "+app, func(ctx context.Context, milvus *ragMilvus) error {
		var searchErr error
		results, searchErr = milvus.search(ctx, ragCollectionName(app), request.Question, request.Limit)
		return searchErr
	})
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "Document retrieval failed: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"results": results})
}

func handleRAGSearchRoute(w http.ResponseWriter, r *http.Request) {
	app, _ := r.Context().Value(ragAppContextKey{}).(string)
	if !developmentApplicationHost(app) {
		http.NotFound(w, r)
		return
	}
	handleRAGSearch(app, w, r)
}

func cleanupAppRAG(ctx context.Context, app string, deleteUser bool) error {
	// Deleting the OpenServerless user removes the whole service namespace. Do
	// not touch local originals until that remote deletion has succeeded.
	if deleteUser {
		return nil
	}
	appDir, directoryExists, err := existingRAGDataDir(app)
	if err != nil {
		return err
	}
	config, err := loadTrustantConfig()
	if err != nil {
		return err
	}
	mayExist := config.Apps[app] != nil && config.Apps[app].RAGCollectionMayExist
	if directoryExists {
		marked, err := ragCollectionMayExist(appDir)
		if err != nil {
			return err
		}
		mayExist = mayExist || marked
	}
	if !directoryExists && !mayExist {
		return nil
	}
	if mayExist {
		if err := withRAGMilvus(ctx, app, "delete RAG data for "+app, func(ctx context.Context, milvus *ragMilvus) error {
			return milvus.dropCollection(ctx, ragCollectionName(app))
		}); err != nil {
			return fmt.Errorf("could not remove the app's Milvus collection: %w", err)
		}
		if directoryExists {
			marker := filepath.Join(appDir, "collection-pending")
			if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
			if current := cfg.Apps[app]; current != nil {
				current.RAGCollectionMayExist = false
			}
			return nil
		}); err != nil {
			return fmt.Errorf("record RAG collection cleanup: %w", err)
		}
	}
	return nil
}

func removeAppRAGFiles(app string) error {
	appDir, exists, err := existingRAGDataDir(app)
	if err != nil || !exists {
		return err
	}
	return os.RemoveAll(appDir)
}

func uploadContentType(filename, declared string) string {
	if mediaType, _, err := mime.ParseMediaType(declared); err == nil && mediaType != "" {
		return mediaType
	}
	if mediaType := mime.TypeByExtension(filepath.Ext(filename)); mediaType != "" {
		return mediaType
	}
	return "application/octet-stream"
}
