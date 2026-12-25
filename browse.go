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

// The data browsers (spec/23-browsers.md, ported from upstream trustant/trustant):
// PostgreSQL, Redis, Milvus and the two S3 buckets of an app, for its user. One
// page, mcpviews/workbench.html, is a view of the MCP server (mcpworkbench.go) and
// a panel of the web workbench (handleBrowse). It names a function of viewCalls;
// the credentials of the services stay here.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/trustant/trustant/internal/databrowse"
	"github.com/trustant/trustant/internal/httpjson"
	"github.com/trustant/trustant/internal/opsconfig"
	"github.com/trustant/trustant/internal/runtimelog"
)

const (
	browseTimeout = 30 * time.Second
	// browseViewCSP gives the page no network and an opaque origin, also when it
	// is opened by itself: it talks to the page around it through postMessage.
	browseViewCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-scripts allow-forms allow-popups allow-downloads"
)

// ---------------------------------------------------------------------------
// The services of an app
// ---------------------------------------------------------------------------

var errNoAppServices = errors.New("the services of this app are not known yet: launch it once")

// appServicesPath is next to the app's private mcp.json and goes away with it when
// the app is deleted (runtimelog.RemoveDir).
func appServicesPath(app string) (string, error) {
	log, err := runtimelog.OpsDevelPath(app)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(log), "services.json"), nil
}

// saveAppServices keeps the services app has right after its login.
// ~/.ops/config.json holds those of whichever app logged in last.
func saveAppServices(app string, cfg *opsconfig.Config) error {
	path, err := appServicesPath(app)
	if err != nil {
		return err
	}
	return writeJSONAtomic(path, cfg, 0o600)
}

func loadAppServices(app string) (*opsconfig.Config, error) {
	path, err := appServicesPath(app)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoAppServices
	}
	if err != nil {
		return nil, err
	}
	var cfg opsconfig.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("the saved services of %s cannot be read: launch it again", app)
	}
	return &cfg, nil
}

type browserStatus struct {
	ID        string `json:"id"` // the tab of the page
	Title     string `json:"title"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// browserStatuses says which browsers have a service to show.
func browserStatuses(app string) []browserStatus {
	cfg, err := loadAppServices(app)
	if err != nil {
		cfg = &opsconfig.Config{}
	}
	disabled := func(missing bool, reason string) string {
		switch {
		case err != nil:
			return err.Error()
		case missing:
			return reason
		}
		return ""
	}
	redis := disabled(cfg.Redis.Service == "" || cfg.Redis.Port == 0, "Redis is not enabled for this app")
	if redis == "" {
		if err := databrowse.ValidRedisPrefix(cfg.Redis.Prefix); err != nil {
			redis = err.Error()
		}
	}
	list := []browserStatus{
		{ID: "postgres", Title: "PostgreSQL", Reason: disabled(cfg.Postgres.URL == "", "PostgreSQL is not enabled for this app")},
		{ID: "redis", Title: "Redis", Reason: redis},
		{ID: "milvus", Title: "Milvus", Reason: disabled(cfg.Milvus.Host == "", "Milvus is not enabled for this app")},
		{ID: "web", Title: "Web files", Reason: disabled(cfg.S3.Host == "" || cfg.S3.Bucket.Static == "", "this app has no web bucket")},
		{ID: "data", Title: "Data files", Reason: disabled(cfg.S3.Host == "" || cfg.S3.Bucket.Data == "", "this app has no data bucket")},
	}
	for i := range list {
		list[i].Available = list[i].Reason == ""
	}
	return list
}

// ---------------------------------------------------------------------------
// What the pages can call
// ---------------------------------------------------------------------------

// viewCall is a function of a Trustant page on one app.
type viewCall struct {
	web bool // also from the web workbench, whose panel shows data and functions only
	run func(ctx context.Context, app string, arguments json.RawMessage) (map[string]any, error)
}

func onApp[In any](run func(context.Context, string, In) (map[string]any, error)) viewCall {
	return viewCall{run: func(ctx context.Context, app string, arguments json.RawMessage) (map[string]any, error) {
		var in In
		if len(arguments) > 0 {
			if err := json.Unmarshal(arguments, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
		}
		return run(ctx, app, in)
	}}
}

// onData is a function on the services of the app.
func onData[In any](run func(context.Context, *opsconfig.Config, In) (map[string]any, error)) viewCall {
	call := onApp(func(ctx context.Context, app string, in In) (map[string]any, error) {
		cfg, err := loadAppServices(app)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, browseTimeout)
		defer cancel()
		return run(ctx, cfg, in)
	})
	call.web = true
	return call
}

func alsoWeb(call viewCall) viewCall {
	call.web = true
	return call
}

var viewCalls = map[string]viewCall{
	"services": alsoWeb(onApp(func(_ context.Context, app string, _ mcpNoArgs) (map[string]any, error) {
		return map[string]any{"browsers": browserStatuses(app)}, nil
	})),

	"pg_schema":  onData(databrowse.PgSchema),
	"pg_columns": onData(databrowse.PgColumns),
	"pg_rows":    onData(databrowse.PgRows),
	"pg_query":   onData(databrowse.PgQuery),

	"redis_scan":   onData(databrowse.RedisScan),
	"redis_get":    onData(databrowse.RedisGet),
	"redis_set":    onData(databrowse.RedisSet),
	"redis_del":    onData(databrowse.RedisDel),
	"redis_expire": onData(databrowse.RedisExpire),

	"milvus_collections": onData(databrowse.MilvusCollections),
	"milvus_describe":    onData(databrowse.MilvusDescribe),
	"milvus_query":       onData(databrowse.MilvusQuery),
	"milvus_delete":      onData(databrowse.MilvusDelete),

	"s3_list":   onData(databrowse.S3List),
	"s3_read":   onData(databrowse.S3Read),
	"s3_upload": onData(databrowse.S3Upload),
	"s3_delete": onData(databrowse.S3Delete),

	"api_list": alsoWeb(onApp(func(_ context.Context, app string, _ mcpNoArgs) (map[string]any, error) {
		if _, err := mcpAppRoot(app); err != nil {
			return nil, err
		}
		host, err := opsHost(app)
		if err != nil {
			return nil, err
		}
		return map[string]any{"host": host, "functions": actionStatus(app)}, nil
	})),
	"api_fetch": alsoWeb(onApp(func(ctx context.Context, app string, in mcpFetchArgs) (map[string]any, error) {
		return appFetch(ctx, app, in)
	})),

	"code_list":   onApp(codeList),
	"code_read":   onApp(codeRead),
	"code_write":  onApp(codeWrite),
	"code_delete": onApp(codeDelete),

	"app_variables":     onApp(appVariables),
	"app_variables_set": onApp(setAppVariables),
	"app_delete":        onApp(deleteAppFromView),
	"push_state":        onApp(pushState),
	"push_run":          onApp(pushFromView),
}

// ---------------------------------------------------------------------------
// The panel of the web workbench
// ---------------------------------------------------------------------------

// handleBrowse serves /api/browse/view, the page, and /api/browse/call, its calls:
// web/js/viewhost.js sends them, with the app the workbench has open.
func handleBrowse(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/browse/view":
		if !httpjson.RequireMethod(w, r, http.MethodGet) {
			return
		}
		header := w.Header()
		header.Set("Content-Type", "text/html; charset=utf-8")
		header.Set("Cache-Control", "no-store")
		header.Set("Content-Security-Policy", browseViewCSP)
		header.Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, viewPage(workbenchPage, ""))
	case "/api/browse/call":
		if !httpjson.RequireMethod(w, r, http.MethodPost) {
			return
		}
		var req struct {
			App       string          `json:"app"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpjson.WriteError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
		call, ok := viewCalls[req.Name]
		if !ok || !call.web {
			httpjson.WriteError(w, http.StatusBadRequest, "Unknown function")
			return
		}
		if !mcpAppExists(req.App) {
			httpjson.WriteError(w, http.StatusNotFound, "Application not found")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		result, err := call.run(r.Context(), req.App, req.Arguments)
		if err != nil {
			// The page shows it: a refusal of the service is not one of Trustant.
			httpjson.Write(w, map[string]string{"error": err.Error()})
			return
		}
		httpjson.Write(w, map[string]any{"result": result})
	default:
		http.NotFound(w, r)
	}
}
