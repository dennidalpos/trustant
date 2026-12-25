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
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/settings"
	"github.com/trustant/trustant/internal/timeouts"
)

// handleTestModel handles GET /api/testmodel - tests the OpenAI API connection
// testModelResult is the outcome of a hello-prompt connectivity probe against
// the configured small model. Exactly one of OK / Warning / AuthRequired is
// true (Error is set when the request itself failed before we could classify
// the upstream response).
type testModelResult struct {
	OK           bool
	Warning      string
	AuthRequired bool
	Error        string
}

// runTestModel asks Pi's configured default model to reply "OK" using the
// resolved provider URL and cfg.APIKey. Pi has no small-model role, so the
// connectivity probe must exercise the exact model the coding session will use.
// Asserting on the reply content — not merely on a well-formed response —
// catches a model that answers but is not actually usable.
func runTestModel(cfg *trustantConfig) testModelResult {
	if cfg == nil {
		return testModelResult{Error: "configuration not loaded"}
	}
	if cfg.Pi == nil || strings.TrimSpace(cfg.Pi.Default) == "" {
		return testModelResult{Error: "pi.default not defined in trustant.json"}
	}
	model := cfg.Pi.Default

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	apiKey := effectiveAPIKey(cfg)
	if baseURL == "" {
		return testModelResult{Error: "base_url not defined in trustant.json"}
	}
	if cfg.Provider == "ollama" {
		ollamaRoot, _ := resolveOllamaRoot(cfg)
		baseURL = strings.TrimRight(ollamaRoot, "/") + "/v1"
	}

	log.Printf("Testing model %s at %s...", model, baseURL)
	// A cold model can need minutes to load on a slow PC, so every provider
	// gets the generous limit that only the remote Private AI had before.
	timeout := timeouts.Scaled(180 * time.Second)
	client := &http.Client{Timeout: timeout}
	reqBody, _ := json.Marshal(map[string]interface{}{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "Reply with exactly: OK"},
		},
		"stream": false,
	})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return testModelResult{Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Test model %s error: %s", model, err)
		if cfg.Provider == "private" {
			return testModelResult{Error: privateModelProbeError(err, timeout, "Could not reach the Private AI endpoint")}
		}
		return testModelResult{Error: err.Error()}
	}
	defer resp.Body.Close()

	body, err := httpjson.ReadUpstreamBody(resp.Body)
	if err != nil && cfg.Provider == "private" {
		log.Printf("Test model %s response read error: %s", model, err)
		return testModelResult{Error: privateModelProbeError(err, timeout, "Could not read the Private AI response")}
	}
	bodyStr := string(body)
	log.Printf("Test model %s response: %s", model, bodyStr)

	if resp.StatusCode != http.StatusOK || strings.HasPrefix(strings.TrimSpace(bodyStr), `{"error"`) || !strings.Contains(bodyStr, `"choices"`) {
		message := ollamaErrorMessage(bodyStr)
		if cfg.Provider != "trustant" && isOllamaSigninRequired(message) {
			return testModelResult{AuthRequired: true, Warning: message}
		}
		return testModelResult{Warning: message}
	}

	// A well-formed completion is not proof the model is usable. Require it to
	// actually confirm. "Contains ok" tolerates small models adding punctuation
	// or a stray word while still failing on refusals and empty completions.
	var completion struct {
		Choices []struct {
			// any: these only explain an empty reply, so an unusual type in
			// them must not fail the decoding of a model that answered.
			FinishReason any `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
				// Providers return the reasoning text under either name.
				Reasoning        any `json:"reasoning"`
				ReasoningContent any `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &completion); err != nil || len(completion.Choices) == 0 {
		return testModelResult{Warning: "model did not confirm: " + truncateForWarning(bodyStr)}
	}
	choice := completion.Choices[0]
	content := strings.TrimSpace(choice.Message.Content)
	if content == "" {
		finishReason, _ := choice.FinishReason.(string)
		reasoning, _ := choice.Message.Reasoning.(string)
		reasoningContent, _ := choice.Message.ReasoningContent.(string)
		hasReasoning := strings.TrimSpace(reasoning+reasoningContent) != ""
		return testModelResult{Warning: emptyReplyWarning(finishReason, hasReasoning)}
	}
	if !strings.Contains(strings.ToLower(content), "ok") {
		return testModelResult{Warning: "model did not confirm: " + truncateForWarning(content)}
	}

	return testModelResult{OK: true}
}

// privateModelProbeError classifies timeouts both before and after response headers.
func privateModelProbeError(err error, timeout time.Duration, fallback string) string {
	var timeoutErr net.Error
	if errors.As(err, &timeoutErr) && timeoutErr.Timeout() {
		return fmt.Sprintf("The Private AI connection test timed out (limit: %g seconds). The model may still be loading. Try again.", timeout.Seconds())
	}
	return fallback + ": " + err.Error()
}

// emptyReplyWarning explains a completion without content. Reasoning alone is
// not a confirmation: the coding session needs the reply itself.
func emptyReplyWarning(finishReason string, hasReasoning bool) string {
	warning := "model did not confirm: the reply is empty"
	if hasReasoning {
		warning += ", only reasoning text was returned"
	}
	if finishReason = truncateForWarning(finishReason); finishReason != "" {
		warning += " (finish_reason: " + finishReason + ")"
	}
	return warning
}

// truncateForWarning keeps a failed probe's reply short enough to render in the
// configure stream and the splash alert.
func truncateForWarning(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 80 {
		return s[:80]
	}
	return s
}

func handleTestModel(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	w.Header().Set("Content-Type", "application/json")

	cfg, err := loadTrustantConfig()
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	res := runTestModel(cfg)
	switch {
	case res.Error != "":
		json.NewEncoder(w).Encode(map[string]string{"error": res.Error})
	case res.AuthRequired:
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":         res.Warning,
			"auth_required": true,
		})
	case res.OK:
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	default:
		json.NewEncoder(w).Encode(map[string]string{
			"status":  "warning",
			"warning": res.Warning,
		})
	}
}

func ollamaErrorMessage(bodyStr string) string {
	var payload struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(bodyStr), &payload); err == nil {
		var message string
		if err := json.Unmarshal(payload.Error, &message); err == nil && message != "" {
			return message
		}
		var detail struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(payload.Error, &detail); err == nil && detail.Message != "" {
			return detail.Message
		}
	}
	return strings.TrimSpace(bodyStr)
}

func isOllamaSigninRequired(message string) bool {
	lower := strings.ToLower(message)
	if strings.Contains(lower, "usage limit") || strings.Contains(lower, "usage credits") ||
		strings.Contains(lower, "quota") || strings.Contains(lower, "upgrade") {
		return false
	}
	for _, token := range []string{
		"not logged in",
		"not signed in",
		"sign in",
		"sign-in",
		"signin",
		"unauthorized",
		"authentication",
		"401",
		"internal service error",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// handleOllamaConnect returns the browser URL needed to connect the Ollama CLI
// identity used by Trustant to Ollama Cloud. The backend always invokes
// `ollama signin` and scrapes its output for the first https://ollama.com/connect
// URL — query strings from the calling page are not forwarded.
func handleOllamaConnect(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodGet) {
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if connectURL := runOllamaSignin(); connectURL != "" {
		json.NewEncoder(w).Encode(map[string]string{"url": connectURL})
		return
	}

	json.NewEncoder(w).Encode(map[string]string{
		"error": "Could not obtain an Ollama Cloud sign-in URL — run `ollama signin` in a terminal.",
	})
}

// runOllamaSignin executes `ollama signin` and returns the first
// https://ollama.com/connect URL it finds in the output, or "" if none.
var ollamaConnectURLPattern = regexp.MustCompile(`(?:^|[\s"'(<])(https://ollama\.com/connect\S*)`)

func runOllamaSignin() string {
	cmd := exec.Command("ollama", "signin")
	cmd.Env = ollamaSigninEnv()
	log.Printf("ollama signin: running %s with HOME=%s", strings.Join(cmd.Args, " "), envValue(cmd.Env, "HOME"))
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	output := out.String()
	if err != nil {
		log.Printf("ollama signin: exited with error: %s; output:\n%s", err, output)
	} else {
		log.Printf("ollama signin: output:\n%s", output)
	}
	if m := ollamaConnectURLPattern.FindStringSubmatch(output); m != nil {
		return m[1]
	}
	return ""
}

func ollamaSigninEnv() []string {
	env := os.Environ()
	if home := strings.TrimSpace(settings.WorkspaceDir); home != "" {
		env = append(env, "HOME="+home)
	}
	if endpoint := strings.TrimSpace(settings.OllamaEndpoint); endpoint != "" {
		env = append(env, "OLLAMA_HOST="+endpoint)
	}
	return env
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimPrefix(env[i], prefix)
		}
	}
	return ""
}

// metadataAddrs are the cloud metadata services outside the link-local range.
// Other private addresses stay allowed: Ollama and LAN providers live there.
var metadataAddrs = map[netip.Addr]bool{
	netip.MustParseAddr("fd00:ec2::254"):   true, // AWS, IPv6
	netip.MustParseAddr("fd20:ce::254"):    true, // Google Cloud, IPv6
	netip.MustParseAddr("100.100.100.200"): true, // Alibaba Cloud
	netip.MustParseAddr("192.0.0.192"):     true, // Oracle Cloud
	netip.MustParseAddr("168.63.129.16"):   true, // Azure WireServer
}

// checkDiscoverAddr refuses the addresses where cloud metadata services answer.
func checkDiscoverAddr(ip netip.Addr) error {
	ip = ip.Unmap().WithZone("")
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return errors.New("link-local addresses are not allowed")
	}
	if metadataAddrs[ip] {
		return errors.New("cloud metadata addresses are not allowed")
	}
	return nil
}

// discoverTransport carries the requests of handleDiscoverModels and refuses
// metadata addresses when it connects, so a host name that resolves to one and
// a redirect to one are covered too, not only an address written in the URL.
// Behind HTTP_PROXY/HTTPS_PROXY the proxy connects: only the URL check applies.
var discoverTransport = func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, Control: refuseMetadataAddr}).DialContext
	return transport
}()

// refuseMetadataAddr is a net.Dialer Control: address is the resolved IP and port.
func refuseMetadataAddr(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("unexpected address %q: %w", address, err)
	}
	return checkDiscoverAddr(target.Addr())
}

// handleDiscoverModels proxies GET <base_url>/models against any
// OpenAI-compatible provider so the browser can list available models without
// CORS or mixed-content issues. Body shape: {"base_url": "...", "api_key": "..."}.
// When the saved provider is Ollama the host must be a routable LAN address —
// 127.0.0.1 / localhost are rejected because trustable-app runs inside a k3s VM
// and a loopback there is not the user's loopback.
func handleDiscoverModels(w http.ResponseWriter, r *http.Request) {
	if !httpjson.RequireMethod(w, r, http.MethodPost) {
		return
	}
	w.Header().Set("Content-Type", "application/json")

	var req struct {
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
		// InstanceID reads a saved Ollama instance (URL and its stored key), so
		// the browser never needs to hold the key.
		InstanceID string `json:"instance_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "Invalid JSON: " + err.Error()})
		return
	}
	if req.InstanceID != "" {
		saved, err := loadTrustantConfig()
		inst := findOllamaInstance(saved, req.InstanceID)
		if err != nil || inst == nil {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "Unknown Ollama instance"})
			return
		}
		req.BaseURL = inst.URL + "/v1"
		req.APIKey = readOllamaInstanceKey(inst.ID)
	}
	if req.APIKey == maskedAPIKey {
		key, err := storedAPIKey(req.BaseURL)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		req.APIKey = key
	}
	baseURL := strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	if baseURL == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "base_url is required"})
		return
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "base_url must be a parseable URL with scheme and host"})
		return
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "base_url must use http or https"})
		return
	}
	if parsed.User != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "base_url must not contain credentials"})
		return
	}
	// Never let this proxy reach cloud metadata services. This answers early for
	// an address in the URL; discoverTransport enforces it.
	if ip, err := netip.ParseAddr(parsed.Hostname()); err == nil {
		if err := checkDiscoverAddr(ip); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "base_url: " + err.Error()})
			return
		}
	}

	// Ollama-mode loopback guard: Trustant runs in a VM and cannot reach the
	// host's loopback. Only enforce for Ollama (other providers may legitimately
	// route via localhost from within the VM, e.g. side-cars), and not for a
	// saved instance, which may be a tunnel on this machine (resolveOllamaRoot).
	cfg, cfgErr := loadTrustantConfig()
	if req.InstanceID == "" && cfgErr == nil && cfg.Provider == "ollama" {
		host := parsed.Hostname()
		if host == "127.0.0.1" || strings.EqualFold(host, "localhost") {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "Use the LAN IP of your machine, not 127.0.0.1 / localhost — Trustant runs inside a VM and cannot reach your loopback.",
			})
			return
		}
	}

	target := baseURL + "/models"
	apiKey := strings.TrimSpace(req.APIKey)
	log.Printf("discover-models: GET %s", target)
	client := &http.Client{Timeout: 5 * time.Second, Transport: discoverTransport}
	httpReq, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	if apiKey != "" && apiKey != "dummy" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		log.Printf("discover-models: %s failed: %s", target, err)
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{"error": "Cannot reach " + target + ": " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := httpjson.ReadUpstreamBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		log.Printf("discover-models: %s returned %d: %s", target, resp.StatusCode, strings.TrimSpace(string(body)))
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{
			"error": fmt.Sprintf("Provider at %s returned status %d", target, resp.StatusCode),
		})
		return
	}

	// OpenAI-compatible shape: {"object": "list", "data": [{"id": "...", ...}, ...]}.
	// Each entry is decoded whole so the limits some providers add next to the
	// id (context_length, max_model_len, ...) reach the model table.
	var parsedBody struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &parsedBody); err != nil {
		log.Printf("discover-models: parse error: %s; body: %s", err, strings.TrimSpace(string(body)))
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": "Invalid response: " + err.Error()})
		return
	}
	names := make([]string, 0, len(parsedBody.Data))
	limits := map[string]map[string]int{}
	for _, m := range parsedBody.Data {
		id, _ := m["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		names = append(names, id)
		maxToken, maxOutput := discoveredModelLimits(m)
		if maxToken > 0 || maxOutput > 0 {
			entry := map[string]int{}
			if maxToken > 0 {
				entry["maxToken"] = maxToken
			}
			if maxOutput > 0 {
				entry["maxOutput"] = maxOutput
			}
			limits[id] = entry
		}
	}
	sort.Strings(names)
	// Ollama's /v1/models carries no sizes; when the endpoint is an Ollama
	// (its /api/tags answers), read each model's trained context from /api/show.
	if len(limits) == 0 && len(names) > 0 && strings.HasSuffix(baseURL, "/v1") {
		root := strings.TrimSuffix(baseURL, "/v1")
		probe := &http.Client{Timeout: 5 * time.Second, Transport: discoverTransport}
		if _, err := ollamaModelNames(root, probe); err == nil {
			for name, n := range ollamaContextLengths(root, names, apiKey, probe) {
				limits[name] = map[string]int{"maxToken": n}
			}
		}
	}
	log.Printf("discover-models: %s returned %d models, %d with limits", target, len(names), len(limits))
	json.NewEncoder(w).Encode(map[string]interface{}{"models": names, "limits": limits})
}
