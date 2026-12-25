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

package databrowse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/trustant/trustant/internal/opsconfig"
)

func TestMilvusToolsAgainstFakeServer(t *testing.T) {
	var seen []map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		seen = append(seen, map[string]any{"path": r.URL.Path, "auth": r.Header.Get("Authorization"), "body": body})
		mu.Unlock()
		switch r.URL.Path {
		case "/v2/vectordb/collections/list":
			w.Write([]byte(`{"code":0,"data":["docs"]}`))
		case "/v2/vectordb/collections/get_stats":
			w.Write([]byte(`{"code":0,"data":{"rowCount":3}}`))
		case "/v2/vectordb/collections/get_load_state":
			w.Write([]byte(`{"code":0,"data":{"loadState":"LoadStateLoaded"}}`))
		case "/v2/vectordb/entities/query":
			w.Write([]byte(`{"code":0,"data":[{"id":471315372225857053,"small":1,"text":"a","vec":[0.1,0.2,0.3,0.4,0.5,0.6,0.7,0.8,0.9,1.0]}]}`))
		case "/v2/vectordb/collections/describe":
			w.Write([]byte(`{"code":100,"message":"collection not found"}`))
		default:
			w.Write([]byte(`{"code":0,"data":{}}`))
		}
	}))
	defer srv.Close()

	cfg := &opsconfig.Config{}
	cfg.Milvus.Host, cfg.Milvus.Port = serverAddress(t, srv)
	cfg.Milvus.Token, cfg.Milvus.DB.Name = "u:p", "appdb"
	ctx := context.Background()

	res, err := MilvusCollections(ctx, cfg, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	c := res["collections"].([]map[string]any)[0]
	if c["name"] != "docs" || fmt.Sprint(c["rows"]) != "3" || c["load_state"] != "LoadStateLoaded" {
		t.Fatalf("collections: %v", res)
	}
	q, err := MilvusQuery(ctx, cfg, milvusQueryArgs{Collection: "docs", Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	row := q["rows"].([]any)[0].(map[string]any)
	if shown, _ := json.Marshal([]any{row["id"], row["small"]}); string(shown) != `["471315372225857053",1]` {
		t.Fatalf("JavaScript would round the id: %s", shown)
	}
	vec := row["vec"].(map[string]any)
	if vec["dim"] != 10 || len(vec["vector"].([]any)) != browseMilvusVectorShow || q["limit"] != browseMilvusLimit {
		t.Fatalf("query must shorten vectors and cap the limit: %v", q)
	}
	if _, err := MilvusDescribe(ctx, cfg, milvusCollectionArgs{Collection: "nope"}); err == nil || !strings.Contains(err.Error(), "collection not found") {
		t.Fatalf("a Milvus error code must surface: %v", err)
	}
	if _, err := MilvusDelete(ctx, cfg, milvusDeleteArgs{Collection: "docs", Filter: "  "}); err == nil {
		t.Fatal("delete without a filter must be refused")
	}
	if _, err := MilvusQuery(ctx, cfg, milvusQueryArgs{Collection: `a"b`}); err == nil {
		t.Fatal("an invalid collection name must be refused")
	}
	for _, s := range seen {
		if s["auth"] != "Bearer u:p" || s["body"].(map[string]any)["dbName"] != "appdb" {
			t.Errorf("every call carries the app's token and database: %v", s)
		}
	}
	if _, err := MilvusCollections(ctx, &opsconfig.Config{}, struct{}{}); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("no Milvus: %v", err)
	}
}
