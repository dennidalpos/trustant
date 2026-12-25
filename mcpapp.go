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

// The current app's frontend as an MCP App (spec/22-mcpserver.md): app_show
// builds it into one HTML page, the ui:// resource an MCP App host such as Claude
// renders. The shim in the page (mcpviews/shim.js) sends the app's fetch() to
// app_fetch, which calls the deployed functions, and loads the page again when
// app_version reports a new one. No Vite dev server runs.

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/workfiles"
)

const (
	mcpAppURI          = "ui://trustant/app.html"
	mcpViewMIME        = "text/html;profile=mcp-app"
	mcpAppBuildTimeout = 5 * time.Minute
	mcpAppPublicMax    = 2 << 20  // a file of public/ put into the page
	mcpAppPublicTotal  = 10 << 20 // all of them
	mcpFetchMaxBody    = 8 << 20
	mcpFetchTimeout    = 60 * time.Second
	mcpAppVersionMark  = "__TRUSTANT_BUNDLE_VERSION__"
	mcpAppReminder     = "The frontend changed: call app_show to show it to the user."
	// mcpAppBuildDir is ignored by Git and by the dev server, and `vite` resolves
	// from it. The same path is in mcpviews/vite.config.mjs.
	mcpAppBuildDir = "node_modules/.trustant-mcpapp"
)

// mcpAppPiece is how much of the page one app_bundle answer carries. Hosts do
// not take a tool result of megabytes.
var mcpAppPiece = 64 << 10

//go:embed mcpviews/shim.js
var mcpAppShim string

//go:embed mcpviews/vite.config.mjs
var mcpAppViteConfig []byte

// ---------------------------------------------------------------------------
// The last page of the app
// ---------------------------------------------------------------------------

// appBundle is the last page built for one app. A failure is kept too, next to
// the page before it, so an unchanged app is not built only to fail again.
type appBundle struct {
	app      string
	version  string // of the page without the shim; "" when none was built yet
	page     string
	sources  time.Time // the newest source the build saw
	warnings []string
	problem  string
}

// appBundler builds one page at a time, in the background.
type appBundler struct {
	build func(ctx context.Context, root string) (page string, warnings []string, err error)

	mu   sync.Mutex
	last appBundle
	done chan struct{} // closed when the build under way ends; nil without one
}

var mcpBundles = &appBundler{build: buildAppPage}

// current is the last page of app and whether its sources changed since.
func (b *appBundler) current(app, root string) (appBundle, bool) {
	newest := newestFrontendSource(root)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.app != app {
		return appBundle{app: app}, true
	}
	return b.last, newest.After(b.last.sources)
}

// refresh starts a build when the page of app is stale. It returns a channel that
// is closed when the build under way ends, or nil when there is nothing to do.
func (b *appBundler) refresh(app, root string) <-chan struct{} {
	newest := newestFrontendSource(root)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done != nil {
		return b.done
	}
	if b.last.app == app && !newest.After(b.last.sources) {
		return nil
	}
	done := make(chan struct{})
	b.done = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpAppBuildTimeout)
		defer cancel()
		page, warnings, err := b.build(ctx, root)
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.last.app != app {
			b.last = appBundle{app: app}
		}
		b.last.sources = newest
		if err != nil {
			b.last.problem = err.Error()
		} else {
			sum := sha256.Sum256([]byte(page))
			version := hex.EncodeToString(sum[:8])
			b.last = appBundle{app: app, version: version, page: injectShim(page, version), sources: newest, warnings: warnings}
		}
		b.done = nil
		close(done)
	}()
	return done
}

// ensure waits for a page as new as the sources are now. Like the preparation of
// an app, it gives up before the agent does; the build goes on.
func (b *appBundler) ensure(ctx context.Context, app, root string, wait time.Duration) (appBundle, error) {
	wanted := newestFrontendSource(root)
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		done := b.refresh(app, root)
		b.mu.Lock()
		last := b.last
		b.mu.Unlock()
		if last.app == app && !last.sources.Before(wanted) {
			return last, nil
		}
		if done == nil {
			continue // that build ended between the two looks
		}
		select {
		case <-done:
		case <-ctx.Done():
			return appBundle{}, ctx.Err()
		case <-deadline.C:
			return appBundle{}, fmt.Errorf("the frontend of %s is still building: try again in a minute", app)
		}
	}
}

// Folders of the app root that never change the page.
var notFrontend = map[string]bool{"packages": true, "node_modules": true}

// besideFrontend reports whether an entry of the app root is no source of the
// page: documents, and dot files but .env. Trustant writes some at every launch,
// and every deploy its record in .ops.
func besideFrontend(name string) bool {
	return notFrontend[name] || strings.EqualFold(path.Ext(name), ".md") ||
		(strings.HasPrefix(name, ".") && !strings.HasPrefix(name, ".env"))
}

// deployBuildDir is the folder of the app that every deploy builds the frontend
// into and uploads, "" when it uploads one that is written by hand: `ops ide
// deploy` runs openserverless.deploy of package.json, then uploads
// openserverless.upload, by default web (oplugins/ide/deploy/info.js).
func deployBuildDir(root string) string {
	var manifest struct {
		OpenServerless struct {
			Deploy string `json:"deploy"`
			Upload string `json:"upload"`
		} `json:"openserverless"`
	}
	data, err := workfiles.ReadWorkbenchFile(root, "package.json", 1<<20)
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.OpenServerless.Deploy == "" {
		return ""
	}
	if manifest.OpenServerless.Upload == "" {
		return filepath.Join(root, "web")
	}
	return filepath.Join(root, filepath.FromSlash(manifest.OpenServerless.Upload))
}

// newestFrontendSource is the time of the newest file or folder that can change
// the page. node_modules is too large to walk: an install writes its lock file.
func newestFrontendSource(root string) time.Time {
	var newest time.Time
	see := func(info fs.FileInfo, err error) {
		if err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	built := deployBuildDir(root)
	_ = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || file == root {
			return nil
		}
		inRoot := filepath.Dir(file) == root
		if d.IsDir() && (file == built || d.Name() == ".acp-data" || workfiles.SkippedDirs[d.Name()] || (inRoot && besideFrontend(d.Name()))) {
			return fs.SkipDir
		}
		if inRoot && besideFrontend(d.Name()) {
			return nil
		}
		see(d.Info())
		return nil
	})
	see(os.Stat(filepath.Join(root, "node_modules", ".package-lock.json")))
	return newest
}

// changesFrontend reports whether a change of the file rel can change the page.
func changesFrontend(rel string) bool {
	first, _, _ := strings.Cut(path.Clean(rel), "/")
	return !notFrontend[first] && !workfiles.SkippedDirs[first] && !strings.HasPrefix(first, ".") && !strings.EqualFold(path.Ext(rel), ".md")
}

// ---------------------------------------------------------------------------
// Building the page
// ---------------------------------------------------------------------------

func buildAppPage(ctx context.Context, root string) (string, []string, error) {
	// An agent has no terminal to install a package it added to package.json.
	if err := refreshNodeDependencies(ctx, root); err != nil {
		return "", nil, err
	}
	vite := filepath.Join(root, "node_modules", ".bin", "vite")
	if _, err := os.Stat(vite); err != nil {
		return "", nil, errors.New("the app has no Vite (node_modules/.bin/vite), which app_show builds the frontend with")
	}
	dir := filepath.Join(root, filepath.FromSlash(mcpAppBuildDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, err
	}
	config := filepath.Join(dir, "vite.config.mjs")
	if err := os.WriteFile(config, mcpAppViteConfig, 0o644); err != nil {
		return "", nil, err
	}
	cmd := exec.CommandContext(ctx, vite, "build", "--config", config, "--mode", "development")
	cmd.Dir = root
	cmd.Env = envsafe.WithoutAuthEnvironment(os.Environ())
	cmd.WaitDelay = 5 * time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("vite build failed: %w\n%s", err, tailLines(string(output), 40))
	}
	return inlinePage(filepath.Join(dir, "dist"), filepath.Join(root, "public"))
}

var (
	pageScript     = regexp.MustCompile(`(?is)<script\b([^>]*?)\bsrc=["']([^"']+)["']([^>]*)>\s*</script>`)
	pageStylesheet = regexp.MustCompile(`(?is)<link\b[^>]*\brel=["']stylesheet["'][^>]*>`)
	// A view shows no favicon, manifest or social preview; inside the page they
	// can weigh more than the app.
	pageHeadOnly = regexp.MustCompile(`(?is)<link\b[^>]*\brel=["'](?:shortcut icon|icon|mask-icon|apple-touch-icon(?:-precomposed)?|manifest|modulepreload)["'][^>]*>|` +
		`<meta\b[^>]*\b(?:property|name)=["'](?:og|twitter):image[^"']*["'][^>]*>`)
	pageHref       = regexp.MustCompile(`(?is)\bhref=["']([^"']+)["']`)
	pageTypeModule = regexp.MustCompile(`(?i)\btype=["']module["']`)
	pageHead       = regexp.MustCompile(`(?i)<head\b[^>]*>`)
	closingScript  = regexp.MustCompile(`(?i)</script`)
	closingStyle   = regexp.MustCompile(`(?i)</style`)
)

// inlinePage puts the script and the stylesheet Vite wrote in dist, and the files
// of public they name, into index.html.
func inlinePage(dist, public string) (string, []string, error) {
	index, err := os.ReadFile(filepath.Join(dist, "index.html"))
	if err != nil {
		return "", nil, fmt.Errorf("the build wrote no index.html: %w", err)
	}
	used := map[string]bool{"index.html": true}
	var problem error
	// asset is the content of a file of dist named in the page, unless it is an
	// address of another site.
	asset := func(reference string) (string, bool) {
		if strings.HasPrefix(reference, "//") || strings.Contains(reference, ":") {
			return "", false
		}
		reference, _, _ = strings.Cut(reference, "?")
		rel := path.Clean(strings.TrimPrefix(reference, "/"))
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return "", false
		}
		data, err := os.ReadFile(filepath.Join(dist, filepath.FromSlash(rel)))
		if err != nil {
			problem = err
			return "", false
		}
		used[rel] = true
		return string(data), true
	}

	// The head tags go first, before there is code that could look like one.
	page := pageHeadOnly.ReplaceAllString(string(index), "")
	page = pageStylesheet.ReplaceAllStringFunc(page, func(tag string) string {
		if href := pageHref.FindStringSubmatch(tag); href != nil {
			if css, ok := asset(href[1]); ok {
				return "<style>" + closingStyle.ReplaceAllString(css, `<\/style`) + "</style>"
			}
		}
		return tag
	})
	page = pageScript.ReplaceAllStringFunc(page, func(tag string) string {
		parts := pageScript.FindStringSubmatch(tag)
		code, ok := asset(parts[2])
		if !ok {
			return tag
		}
		open := "<script>"
		if pageTypeModule.MatchString(parts[1] + parts[3]) {
			open = `<script type="module">`
		}
		return open + closingScript.ReplaceAllString(code, `<\/script`) + "</script>"
	})
	if problem != nil {
		return "", nil, problem
	}
	warnings := []string{}
	for _, rel := range regularFiles(dist) {
		if !used[rel] {
			warnings = append(warnings, "left out of the page: "+rel)
		}
	}
	page, left := inlinePublic(page, public)
	return page, append(warnings, left...), nil
}

// regularFiles lists the files below dir as slash-separated relative paths.
func regularFiles(dir string) []string {
	files := []string{}
	_ = filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if rel, err := filepath.Rel(dir, file); err == nil {
				files = append(files, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	return files
}

// inlinePublic turns the addresses of the files of public into data: URIs. Vite
// leaves them as they are in the code, and makes them relative in the page
// ("./") and in the stylesheet ("../").
func inlinePublic(page, public string) (string, []string) {
	warnings, total := []string{}, 0
	for _, rel := range regularFiles(public) {
		quoted := []string{}
		for _, prefix := range []string{"/", "./", "../"} {
			for _, q := range []string{`""`, `''`, "``", "()"} {
				if address := q[:1] + prefix + rel + q[1:]; strings.Contains(page, address) {
					quoted = append(quoted, address)
				}
			}
		}
		if len(quoted) == 0 {
			continue
		}
		info, err := os.Stat(filepath.Join(public, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		if info.Size() > mcpAppPublicMax || total+int(info.Size()) > mcpAppPublicTotal {
			warnings = append(warnings, "too large for the page: public/"+rel)
			continue
		}
		data, err := os.ReadFile(filepath.Join(public, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		total += len(data)
		uri := dataURI(rel, data)
		for _, address := range quoted {
			page = strings.ReplaceAll(page, address, address[:1]+uri+address[len(address)-1:])
		}
	}
	return page, warnings
}

func dataURI(name string, data []byte) string {
	kind := mime.TypeByExtension(path.Ext(name))
	if kind == "" {
		kind = http.DetectContentType(data)
	}
	return "data:" + strings.ReplaceAll(kind, " ", "") + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// injectShim puts the shim first in the head: before any code of the app.
func injectShim(page, version string) string {
	shim := "<script>" + strings.Replace(mcpAppShim, mcpAppVersionMark, version, 1) + "</script>"
	if head := pageHead.FindStringIndex(page); head != nil {
		return page[:head[1]] + shim + page[head[1]:]
	}
	return shim + page
}

// placeholderPage says why there is no page yet. Its shim loads the page as soon
// as there is one.
func placeholderPage(message string) string {
	return injectShim(`<!doctype html><html><head><meta charset="utf-8"><title>Trustant</title></head>`+
		`<body style="font:14px system-ui,sans-serif;padding:24px;color:#374151;background:#fff"><p style="white-space:pre-wrap">`+
		html.EscapeString(message)+`</p></body></html>`, "")
}

// ---------------------------------------------------------------------------
// app_fetch
// ---------------------------------------------------------------------------

type mcpFetchArgs struct {
	Method  string            `json:"method,omitempty" jsonschema:"HTTP method (default GET)"`
	Path    string            `json:"path" jsonschema:"path and query, below /api/my/"`
	Headers map[string]string `json:"headers,omitempty" jsonschema:"request headers"`
	Body    string            `json:"body,omitempty" jsonschema:"request body, base64"`
}

// Headers net/http sets by itself or that end at each hop. Without
// Accept-Encoding the transport decompresses the answer.
var mcpFetchSkipped = []string{"Host", "Connection", "Content-Length", "Accept-Encoding", "Transfer-Encoding", "Content-Encoding",
	"Keep-Alive", "Upgrade", "Te", "Trailer", "Proxy-Connection", "Proxy-Authorization"}

// mcpFetchClient follows redirects like a browser, but only on the app's host.
var mcpFetchClient = &http.Client{
	Timeout: mcpFetchTimeout,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

// appFetch sends a request of the app's page to its deployed functions, as the
// proxy of the app's vite.config.ts does. The page itself is complete, so any
// other path does not exist.
func appFetch(ctx context.Context, app string, in mcpFetchArgs) (mcpStructured, error) {
	reference, err := url.Parse(in.Path)
	if err != nil || reference.Host != "" || reference.Scheme != "" || !strings.HasPrefix(in.Path, "/") {
		return nil, fmt.Errorf("invalid path %q", in.Path)
	}
	// Cleaned before the check: /api/my/../x is /x.
	clean := path.Clean(reference.Path)
	if !strings.HasPrefix(clean, "/api/my/") {
		return mcpStructured{"status": http.StatusNotFound, "statusText": "Not Found",
			"headers": map[string]string{"content-type": "text/plain"},
			"body":    base64.StdEncoding.EncodeToString([]byte("only /api/my/... is served here"))}, nil
	}
	if strings.HasSuffix(reference.Path, "/") {
		clean += "/"
	}
	body, err := base64.StdEncoding.DecodeString(in.Body)
	if err != nil {
		return nil, fmt.Errorf("the body is not base64: %w", err)
	}
	host, err := opsHost(app)
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("invalid host of %s: %w", app, err)
	}
	target.Path, target.RawQuery = clean, reference.RawQuery
	method := strings.ToUpper(in.Method)
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for name, value := range in.Headers {
		req.Header.Set(name, value)
	}
	for _, name := range mcpFetchSkipped {
		req.Header.Del(name)
	}
	resp, err := mcpFetchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, mcpFetchMaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > mcpFetchMaxBody {
		return nil, fmt.Errorf("the answer is larger than %d bytes", mcpFetchMaxBody)
	}
	headers := map[string]string{}
	for name, values := range resp.Header {
		if !slices.Contains(mcpFetchSkipped, name) {
			headers[strings.ToLower(name)] = strings.Join(values, ", ")
		}
	}
	return mcpStructured{"status": resp.StatusCode, "statusText": http.StatusText(resp.StatusCode), "headers": headers,
		"body": base64.StdEncoding.EncodeToString(data)}, nil
}

// ---------------------------------------------------------------------------
// Tools and resource
// ---------------------------------------------------------------------------

// mcpViewTool marks a tool whose result the host shows in the view uri. The flat
// key is the older name of the same field.
func mcpViewTool(uri string) mcp.Meta {
	return mcp.Meta{"ui": map[string]any{"resourceUri": uri}, "ui/resourceUri": uri}
}

// mcpViewOnly hides a tool from the model: only a view calls it. A host without
// MCP Apps can still list it.
func mcpViewOnly() mcp.Meta { return mcp.Meta{"ui": map[string]any{"visibility": []string{"app"}}} }

// addMCPView registers the page of a view. Everything is inside the page, so
// images and fonts are data: or blob: addresses, which hosts refuse by default.
func addMCPView(server *mcp.Server, uri, name, title, description string, page func(context.Context) string) {
	meta := mcp.Meta{"ui": map[string]any{"csp": map[string]any{"resourceDomains": []string{"data:", "blob:"}}}}
	server.AddResource(&mcp.Resource{URI: uri, Name: name, Title: title, Description: description, MIMEType: mcpViewMIME, Meta: meta},
		func(ctx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: mcpViewMIME, Text: page(ctx), Meta: meta}}}, nil
		})
}

type mcpBundleArgs struct {
	Offset int `json:"offset,omitempty" jsonschema:"byte offset of the piece to return"`
}

// pagePiece is the piece of the page at offset, cut between characters, with the
// offset of the next one: 0 after the last.
func pagePiece(bundle appBundle, offset int) (*mcp.CallToolResult, error) {
	if offset < 0 || offset > len(bundle.page) {
		return nil, fmt.Errorf("there is no offset %d in the page", offset)
	}
	end := min(offset+mcpAppPiece, len(bundle.page))
	for end < len(bundle.page) && end > offset && !utf8.RuneStart(bundle.page[end]) {
		end--
	}
	next := end
	if end == len(bundle.page) {
		next = 0
	}
	result := mcpText(bundle.page[offset:end])
	result.StructuredContent = map[string]any{"next": next, "total": len(bundle.page), "version": bundle.version}
	return result, nil
}

// bundleStatus is what app_version, and app_status for app_show, say about the
// page of the view.
func bundleStatus(app, root string) mcpStructured {
	bundle, stale := mcpBundles.current(app, root)
	status := mcpStructured{"app": app, "version": bundle.version, "stale": stale}
	if bundle.problem != "" {
		status["error"] = bundle.problem
	}
	return status
}

// publishedPage is what this process last deployed of the frontend of an app.
type publishedPage struct {
	deployed time.Time
	sources  time.Time // the newest source before that deploy
}

// pagePublisher remembers the frontends deployed since Trustant started, by app.
type pagePublisher struct {
	mu    sync.Mutex
	pages map[string]publishedPage
}

var publishedPages = &pagePublisher{pages: map[string]publishedPage{}}

// deployWholeApp runs `ops ide deploy`, functions and frontend, in the workbench
// of an app and records the page. It is uploaded also when OpenServerless refused
// a function.
func deployWholeApp(workbenchPath string) ([]byte, error) {
	// Before the deploy: a file saved while it runs may have missed it.
	sources := newestFrontendSource(workbenchPath)
	output, err := opsIDECommand(workbenchPath, "deploy").CombinedOutput()
	if err == nil {
		publishedPages.mu.Lock()
		defer publishedPages.mu.Unlock()
		publishedPages.pages[filepath.Base(workbenchPath)] = publishedPage{deployed: time.Now(), sources: sources}
	}
	return output, err
}

// frontendStatus is what app_status says about the frontend: the page the app
// serves, which app_save and the web UI deploy, apart from the view, which
// app_show builds.
func frontendStatus(app, root string) map[string]any {
	publishedPages.mu.Lock()
	page, ok := publishedPages.pages[app]
	publishedPages.mu.Unlock()
	published := map[string]any{"deployed": "not since Trustant started"}
	if ok {
		published["deployed"] = page.deployed.Format(time.RFC3339)
		published["changed_since"] = newestFrontendSource(root).After(page.sources)
	}
	view := bundleStatus(app, root)
	delete(view, "app")
	return map[string]any{"published": published, "app_show": view}
}

// readyMCPApp is the current app when it is prepared already: what a view polls
// must neither wait for it nor start it.
func readyMCPApp() (app, root string, ok bool) {
	state := mcpInit.snapshot()
	if state.State != mcpReady {
		return state.App, "", false
	}
	root, err := mcpAppRoot(state.App)
	return state.App, root, err == nil
}

func appViewPage(ctx context.Context) string {
	app, root, ok := readyMCPApp()
	if !ok {
		return placeholderPage("The Trustant app is not ready yet. It appears here as soon as it is.")
	}
	bundle, err := mcpBundles.ensure(ctx, app, root, mcpInitWait)
	switch {
	case err != nil:
		return placeholderPage(err.Error())
	case bundle.version == "":
		return placeholderPage("The frontend of " + app + " does not build:\n" + bundle.problem)
	}
	return bundle.page
}

func registerMCPAppView(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "app_show", Meta: mcpViewTool(mcpAppURI),
		Description: "Show the current app's frontend to the user in the conversation. It builds the frontend and returns the version, or the build error to fix. " +
			"Call it again after changing the frontend. In an agent that shows no MCP Apps it only checks that the frontend builds: the user sees the app in the Trustant web UI."},
		func(ctx context.Context, _ mcpNoArgs) (any, error) {
			return withMCPApp(ctx, func(app, root string) (any, error) {
				bundle, err := mcpBundles.ensure(ctx, app, root, mcpInitWait)
				if err != nil {
					return nil, err
				}
				if bundle.problem != "" {
					if bundle.version != "" {
						return nil, fmt.Errorf("the frontend of %s does not build, the user still sees the version before:\n%s", app, bundle.problem)
					}
					return nil, fmt.Errorf("the frontend of %s does not build:\n%s", app, bundle.problem)
				}
				out := map[string]any{"app": app, "version": bundle.version, "bytes": len(bundle.page)}
				if len(bundle.warnings) > 0 {
					out["warnings"] = bundle.warnings
				}
				return out, nil
			})
		})

	addMCPTool(server, &mcp.Tool{Name: "app_version", Meta: mcpViewOnly(), Annotations: mcpReadOnlyTool(),
		Description: "For the app view only: the version of the page, which is built again when the sources changed."},
		func(context.Context, mcpNoArgs) (any, error) {
			app, root, ok := readyMCPApp()
			if !ok {
				return mcpStructured{"app": app, "version": "", "stale": true}, nil
			}
			mcpBundles.refresh(app, root)
			return bundleStatus(app, root), nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "app_bundle", Meta: mcpViewOnly(), Annotations: mcpReadOnlyTool(),
		Description: "For the app view only: a piece of the page."},
		func(_ context.Context, _ *mcp.CallToolRequest, in mcpBundleArgs) (*mcp.CallToolResult, any, error) {
			app, root, ok := readyMCPApp()
			if !ok {
				return mcpFailure(errors.New("the app is not ready")), nil, nil
			}
			bundle, _ := mcpBundles.current(app, root)
			if bundle.version == "" {
				return mcpFailure(errors.New("there is no page yet: call app_show")), nil, nil
			}
			result, err := pagePiece(bundle, in.Offset)
			if err != nil {
				return mcpFailure(err), nil, nil
			}
			return result, nil, nil
		})

	addMCPTool(server, &mcp.Tool{Name: "app_fetch", Meta: mcpViewOnly(),
		Description: "For the app view only: a request of the page to the app's functions. To test a function use action_invoke."},
		func(ctx context.Context, in mcpFetchArgs) (any, error) {
			return withMCPApp(ctx, func(app, _ string) (any, error) { return appFetch(ctx, app, in) })
		})

	addMCPView(server, mcpAppURI, "app-view", "Trustant app", "The current app's frontend, shown by app_show.", appViewPage)
}
