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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func TestConfigurationSecretsStayOnTheServer(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	origWorkspace, origWorkbench := settings.WorkspaceDir, settings.WorkbenchDir
	settings.WorkspaceDir, settings.WorkbenchDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { settings.WorkspaceDir, settings.WorkbenchDir = origWorkspace, origWorkbench })
	stub := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(stub.Close)

	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		cfg.Provider, cfg.BaseURL, cfg.APIKey = "private", stub.URL+"/v1", "sk-secret-key"
		cfg.License, cfg.ProvisioningToken = "lic_secret", "secret-token"
		cfg.PredefinedEnv = map[string]string{"A": "secret-shared"}
		cfg.Apps = map[string]*AppConfig{"demo": {Password: "secret-password"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	get := httptest.NewRecorder()
	handleConfiguration(get, httptest.NewRequest(http.MethodGet, "/api/configuration", nil))
	if get.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", get.Code, get.Body)
	}
	if strings.Contains(get.Body.String(), "secret") || !strings.Contains(get.Body.String(), `"api_key":"********"`) {
		t.Fatalf("GET leaked a secret or did not mask the key: %s", get.Body)
	}

	post := func(baseURL, key string) *httptest.ResponseRecorder {
		body := `{"provider":"private","base_url":"` + baseURL + `","api_key":"` + key +
			`","models":{"m":{}},"pi":{"default":"m"}}`
		rec := httptest.NewRecorder()
		handleConfiguration(rec, httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(body)))
		return rec
	}
	if rec := post("http://elsewhere.example/v1", maskedAPIKey); rec.Code != http.StatusBadRequest {
		t.Fatalf("masked key must not follow a new base_url: %d %s", rec.Code, rec.Body)
	}
	discover := httptest.NewRecorder()
	handleDiscoverModels(discover, httptest.NewRequest(http.MethodPost, "/api/discover-models",
		strings.NewReader(`{"base_url":"http://elsewhere.example/v1","api_key":"********"}`)))
	if discover.Code != http.StatusBadRequest {
		t.Fatalf("discovery sent the stored key elsewhere: %d %s", discover.Code, discover.Body)
	}
	stored := func() *trustantConfig {
		cfg, err := loadTrustantConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if rec := post(stub.URL+"/v1", maskedAPIKey); rec.Code != http.StatusOK {
		t.Fatalf("save with the masked key: %d %s", rec.Code, rec.Body)
	}
	ws, err := loadWorkspaceConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg := ws; cfg.APIKey != "sk-secret-key" || cfg.License != "lic_secret" || cfg.Apps["demo"] == nil {
		t.Fatalf("stored secrets were lost: %+v", cfg)
	}
	if rec := post(stub.URL+"/v1", "sk-new"); rec.Code != http.StatusOK || stored().APIKey != "sk-new" {
		t.Fatalf("a new key must replace the stored one: %d %s", rec.Code, rec.Body)
	}
}
