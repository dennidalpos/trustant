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
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// compressibleTypes are the static extensions worth compressing.
var compressibleTypes = map[string]bool{".html": true, ".js": true, ".css": true, ".svg": true, ".json": true, ".ico": true}

type staticAsset struct {
	size    int64
	modTime time.Time
	data    []byte
	packed  []byte // gzip form, nil when it is not smaller
	etag    string
}

// staticFiles serves the web folder with an ETag and gzip. WHY: embedded files
// have no modification time, so http.FileServer sends no validator and a browser
// told to revalidate downloads every script and stylesheet again on each page.
// Anything that is not a plain file goes to http.FileServer unchanged.
func staticFiles(files fs.FS) http.Handler {
	fallback := http.FileServer(http.FS(files))
	var cache sync.Map // name -> *staticAsset
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if r.URL.Path == "/" {
			name = "index.html"
		}
		// FileServer redirects /index.html and handles directories itself.
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			strings.HasSuffix(r.URL.Path, "/index.html") ||
			(strings.HasSuffix(r.URL.Path, "/") && r.URL.Path != "/") || !fs.ValidPath(name) {
			fallback.ServeHTTP(w, r)
			return
		}
		info, err := fs.Stat(files, name)
		if err != nil || !info.Mode().IsRegular() {
			fallback.ServeHTTP(w, r)
			return
		}
		var asset *staticAsset
		if cached, ok := cache.Load(name); ok {
			asset = cached.(*staticAsset)
		}
		if asset == nil || asset.size != info.Size() || !asset.modTime.Equal(info.ModTime()) {
			if asset, err = loadStaticAsset(files, name, info); err != nil {
				fallback.ServeHTTP(w, r)
				return
			}
			cache.Store(name, asset)
		}

		data, etag := asset.data, asset.etag
		if asset.packed != nil {
			w.Header().Add("Vary", "Accept-Encoding")
			if acceptsGzip(r) && r.Header.Get("Range") == "" {
				data, etag = asset.packed, etag+"-gzip"
				w.Header().Set("Content-Encoding", "gzip")
			}
		}
		contentType := mime.TypeByExtension(path.Ext(name))
		if contentType == "" {
			contentType = http.DetectContentType(asset.data)
		}
		w.Header().Set("Content-Type", contentType)
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("ETag", `"`+etag+`"`)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	})
}

func loadStaticAsset(files fs.FS, name string, info fs.FileInfo) (*staticAsset, error) {
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	asset := &staticAsset{size: info.Size(), modTime: info.ModTime(), data: data, etag: hex.EncodeToString(sum[:16])}
	if compressibleTypes[path.Ext(name)] {
		var packed bytes.Buffer
		writer, err := gzip.NewWriterLevel(&packed, gzip.BestCompression)
		if err != nil {
			return nil, err
		}
		if _, err := writer.Write(data); err != nil {
			return nil, err
		}
		if err := writer.Close(); err != nil {
			return nil, err
		}
		if packed.Len() < len(data) {
			asset.packed = packed.Bytes()
		}
	}
	return asset, nil
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(coding, "gzip") {
			return strings.ReplaceAll(params, " ", "") != "q=0"
		}
	}
	return false
}
