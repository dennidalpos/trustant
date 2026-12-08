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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// defaultStatusURL is the static status file published with the website. It
// carries the operator `messages` map and one model catalog per provider.
// STATUS_URL in the environment overrides it (testing only).
const defaultStatusURL = "https://trustant.ai/status.json"

// handleStatus fetches the status file and returns it with the top-level
// `messages` map replaced by a single `message` string for the running
// version (see resolveStatus). Used by the splash and applist pages to receive
// per-provider model catalogs (`ollama`, `trustant`) and the operator banner.
func handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// The endpoint is public and every page asks for it, so an answer is
	// reused briefly instead of fetching the website per request.
	body, errMsg := statusFor(StatusURL + "\n" + appVersion)
	if errMsg != "" {
		writeStatusError(w, errMsg)
		return
	}
	writeStatus(w, body)
}

const (
	statusCacheTTL = time.Minute
	// statusFailureTTL is how long a failed fetch is remembered. WHY: the
	// endpoint is public, so without it every anonymous request during an
	// outage would start another outbound fetch of up to 10 s.
	statusFailureTTL = 10 * time.Second
)

var statusCache struct {
	sync.Mutex
	key     string
	body    []byte
	errMsg  string
	expires time.Time
}

// statusFetchMu lets one fetch run at a time: concurrent requests wait for it
// and then read its result from the cache instead of each fetching.
var statusFetchMu sync.Mutex

// statusFor returns the resolved status for key, or an error message, from the
// cache when still fresh and from one fetch otherwise.
func statusFor(key string) ([]byte, string) {
	if body, errMsg, ok := cachedStatus(key); ok {
		return body, errMsg
	}
	statusFetchMu.Lock()
	defer statusFetchMu.Unlock()
	// Another request may have fetched while this one waited.
	if body, errMsg, ok := cachedStatus(key); ok {
		return body, errMsg
	}
	body, errMsg := fetchStatus()
	ttl := statusCacheTTL
	if errMsg != "" {
		ttl = statusFailureTTL
	}
	statusCache.Lock()
	statusCache.key, statusCache.body, statusCache.errMsg, statusCache.expires = key, body, errMsg, time.Now().Add(ttl)
	statusCache.Unlock()
	return body, errMsg
}

func fetchStatus() ([]byte, string) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(StatusURL)
	if err != nil {
		return nil, fmt.Sprintf("status fetch failed: %s", err)
	}
	defer resp.Body.Close()
	body, err := readUpstreamBody(resp.Body)
	if err != nil {
		return nil, fmt.Sprintf("status read failed: %s", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Sprintf("status returned HTTP %d", resp.StatusCode)
	}
	out, err := resolveStatus(body, appVersion)
	if err != nil {
		return nil, fmt.Sprintf("status is not a JSON object: %s", err)
	}
	return out, ""
}

func cachedStatus(key string) ([]byte, string, bool) {
	statusCache.Lock()
	defer statusCache.Unlock()
	if statusCache.key != key || !time.Now().Before(statusCache.expires) {
		return nil, "", false
	}
	return statusCache.body, statusCache.errMsg, true
}

func writeStatus(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

// resolveStatus drops the `messages` map and sets `message` to
// messages[version], else messages["default"], else "". Every other key
// (the provider catalogs) passes through unchanged.
func resolveStatus(body []byte, version string) ([]byte, error) {
	var status map[string]json.RawMessage
	if err := json.Unmarshal(body, &status); err != nil {
		return nil, err
	}
	if status == nil {
		return nil, fmt.Errorf("null")
	}
	var messages map[string]string
	_ = json.Unmarshal(status["messages"], &messages)
	message, ok := messages[version]
	if !ok {
		message = messages["default"]
	}
	delete(status, "messages")
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	status["message"] = encoded
	return json.Marshal(status)
}

// maxUpstreamBody bounds a response read from an external service into memory.
const maxUpstreamBody = 4 << 20

func readUpstreamBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxUpstreamBody+1))
	if err == nil && len(data) > maxUpstreamBody {
		return nil, fmt.Errorf("response larger than %d bytes", maxUpstreamBody)
	}
	return data, err
}

func writeStatusError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadGateway)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
