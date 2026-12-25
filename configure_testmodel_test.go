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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trustant/trustant/internal/settings"
)

func TestRunTestModelRequiresTheModelToConfirm(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   string
		wantOK  bool
		wantErr bool
	}{
		{name: "bare ok", reply: "OK", wantOK: true},
		{name: "ok with filler", reply: "Sure! OK.", wantOK: true},
		{name: "refusal", reply: "I cannot do that", wantOK: false},
		{name: "empty completion", reply: "", wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				payload, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]string{"content": tc.reply}},
					},
				})
				w.Write(payload)
			}))
			defer server.Close()

			res := runTestModel(&trustantConfig{
				Provider: "trustant",
				BaseURL:  server.URL + "/v1",
				APIKey:   "key",
				Pi:       &piConfig{Default: "model"},
			})
			if res.OK != tc.wantOK {
				t.Fatalf("reply %q: OK = %v, want %v (warning %q)", tc.reply, res.OK, tc.wantOK, res.Warning)
			}
			if !tc.wantOK && res.Warning == "" {
				t.Fatalf("a non-confirming reply must carry a warning")
			}
		})
	}
}

func TestRunTestModelExplainsAnEmptyReply(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choice string
		want   string
	}{
		{"no details", `{"message":{"content":""}}`, "model did not confirm: the reply is empty"},
		{"null content", `{"finish_reason":"stop","message":{"content":null}}`, "model did not confirm: the reply is empty (finish_reason: stop)"},
		{"reasoning_content only", `{"finish_reason":"length","message":{"content":"","reasoning_content":"The user wants OK"}}`, "model did not confirm: the reply is empty, only reasoning text was returned (finish_reason: length)"},
		{"reasoning only", `{"finish_reason":"stop","message":{"content":" \n","reasoning":"OK"}}`, "model did not confirm: the reply is empty, only reasoning text was returned (finish_reason: stop)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"choices":[` + tc.choice + `]}`))
			}))
			defer server.Close()

			res := runTestModel(&trustantConfig{
				Provider: "trustant",
				BaseURL:  server.URL + "/v1",
				APIKey:   "key",
				Pi:       &piConfig{Default: "model"},
			})
			if res.OK || res.Warning != tc.want {
				t.Fatalf("OK = %v, warning = %q, want %q", res.OK, res.Warning, tc.want)
			}
		})
	}
}

func TestRunTestModelIgnoresUnusualDiagnosticFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"finish_reason":1,"message":{"content":"OK","reasoning":{"text":"x"},"reasoning_content":[]}}]}`))
	}))
	defer server.Close()

	res := runTestModel(&trustantConfig{
		Provider: "trustant",
		BaseURL:  server.URL + "/v1",
		APIKey:   "key",
		Pi:       &piConfig{Default: "model"},
	})
	if !res.OK {
		t.Fatalf("a model that answered OK was refused: %q", res.Warning)
	}
}

func TestPrivateModelProbeErrorDistinguishesTimeoutFromUnreachableEndpoint(t *testing.T) {
	const unreachable = "Could not reach the Private AI endpoint"
	const timeout = 180 * time.Second

	timedOut := privateModelProbeError(fmt.Errorf("request failed: %w", context.DeadlineExceeded), timeout, unreachable)
	if !strings.Contains(timedOut, "timed out (limit: 180 seconds)") || strings.Contains(timedOut, unreachable) {
		t.Fatalf("unexpected timeout message: %q", timedOut)
	}

	failed := privateModelProbeError(errors.New("connection refused"), timeout, unreachable)
	if failed != unreachable+": connection refused" {
		t.Fatalf("unexpected connection failure message: %q", failed)
	}
}

// The say-OK assertion must not shadow the sign-in classification: the splash
// relies on auth_required to open the Ollama Cloud sign-in modal.
func TestRunTestModelKeepsAuthRequiredPrecedence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"you are not logged in"}`)
	}))
	defer server.Close()

	// provider == "ollama" resolves the probe URL through resolveOllamaRoot,
	// which rewrites a localhost base_url to settings.OllamaEndpoint.
	originalEndpoint := settings.OllamaEndpoint
	settings.OllamaEndpoint = server.URL
	t.Cleanup(func() { settings.OllamaEndpoint = originalEndpoint })

	res := runTestModel(&trustantConfig{
		Provider: "ollama",
		BaseURL:  "http://localhost:11434/v1",
		APIKey:   "dummy",
		Pi:       &piConfig{Default: "model"},
	})
	if !res.AuthRequired {
		t.Fatalf("sign-in failure was not classified as auth_required: %+v", res)
	}
}

func TestRunTestModelReturnsOllamaCreditErrorMessage(t *testing.T) {
	const message = "Add usage credits or subscribe (ref: test-401)"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		fmt.Fprintf(w, `{"error":{"message":%q,"type":"api_error"}}`, message)
	}))
	defer server.Close()

	res := runTestModel(&trustantConfig{
		Provider:        "ollama",
		BaseURL:         server.URL + "/v1",
		OllamaActive:    "fixture",
		OllamaInstances: []ollamaInstance{{ID: "fixture", URL: server.URL}},
		Pi:              &piConfig{Default: "model:cloud"},
	})
	if res.OK || res.AuthRequired || res.Error != "" || res.Warning != message {
		t.Fatalf("unexpected credit error result: %+v", res)
	}
}

func TestDiscoverModelsReturnsProviderLimits(t *testing.T) {
	origWorkspace := settings.WorkspaceDir
	settings.WorkspaceDir = t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir = origWorkspace })

	discover := func(baseURL string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		handleDiscoverModels(rec, httptest.NewRequest(http.MethodPost, "/api/discover-models",
			strings.NewReader(`{"base_url":"`+baseURL+`","api_key":"dummy"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("discover %s: %d %s", baseURL, rec.Code, rec.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"big","context_length":262144,"max_output_tokens":65536},{"id":"plain"}]}`)
	}))
	defer gateway.Close()
	out := discover(gateway.URL + "/v1")
	if got := fmt.Sprint(out["models"]); got != "[big plain]" {
		t.Fatalf("models = %s", got)
	}
	limits, _ := out["limits"].(map[string]any)
	if fmt.Sprint(limits["big"]) != "map[maxOutput:65536 maxToken:262144]" || limits["plain"] != nil {
		t.Fatalf("limits = %v", limits)
	}

	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"llama3.2:3b"}]}`)
		case "/api/tags":
			fmt.Fprint(w, `{"models":[{"name":"llama3.2:3b"}]}`)
		case "/api/show":
			fmt.Fprint(w, `{"model_info":{"general.architecture":"llama","llama.context_length":131072}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ollama.Close()
	limits, _ = discover(ollama.URL + "/v1")["limits"].(map[string]any)
	if fmt.Sprint(limits["llama3.2:3b"]) != "map[maxToken:131072]" {
		t.Fatalf("Ollama limits = %v", limits)
	}
}

func TestRefuseMetadataAddr(t *testing.T) {
	for address, refused := range map[string]bool{
		"169.254.169.254:80":          true,
		"[::ffff:169.254.169.254]:80": true,
		"[fe80::1%eth0]:80":           true,
		"[ff02::1]:80":                true,
		"[fd00:ec2::254]:80":          true,
		"[fd20:ce::254]:80":           true,
		"100.100.100.200:80":          true,
		"[::ffff:100.100.100.200]:80": true,
		"192.0.0.192:80":              true,
		"168.63.129.16:80":            true,
		"[fd00:ec2::1]:80":            false,
		"100.100.100.201:11434":       false,
		"10.0.0.5:11434":              false,
		"127.0.0.1:11434":             false,
		"192.168.1.20:11434":          false,
		"[2001:db8::1]:443":           false,
	} {
		if err := refuseMetadataAddr("tcp", address, nil); (err != nil) != refused {
			t.Errorf("refuseMetadataAddr(%s) = %v, want refused = %v", address, err, refused)
		}
	}
}

// A provider on an allowed address must not lead the proxy to a metadata service.
func TestDiscoverModelsRefusesMetadataAddresses(t *testing.T) {
	origWorkspace := settings.WorkspaceDir
	settings.WorkspaceDir = t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir = origWorkspace })
	redirect := httptest.NewServer(http.RedirectHandler("http://169.254.169.254/latest/meta-data/", http.StatusFound))
	defer redirect.Close()
	redirectAlibaba := httptest.NewServer(http.RedirectHandler("http://100.100.100.200/latest/meta-data/", http.StatusFound))
	defer redirectAlibaba.Close()

	for baseURL, want := range map[string]struct {
		code   int
		reason string
	}{
		redirect.URL + "/v1":          {http.StatusBadGateway, "link-local"},
		redirectAlibaba.URL + "/v1":   {http.StatusBadGateway, "cloud metadata"},
		"http://169.254.169.254/v1":   {http.StatusBadRequest, "link-local"},
		"http://[fe80::1%25lo]:80/v1": {http.StatusBadRequest, "link-local"},
		"http://[fd00:ec2::254]/v1":   {http.StatusBadRequest, "cloud metadata"},
	} {
		rec := httptest.NewRecorder()
		handleDiscoverModels(rec, httptest.NewRequest(http.MethodPost, "/api/discover-models",
			strings.NewReader(`{"base_url":"`+baseURL+`"}`)))
		if rec.Code != want.code || !strings.Contains(rec.Body.String(), want.reason) {
			t.Errorf("%s: %d %s, want %d and the %s reason", baseURL, rec.Code, rec.Body, want.code, want.reason)
		}
	}
}
