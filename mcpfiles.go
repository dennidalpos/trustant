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

// The file tools of the MCP server (spec/22-mcpserver.md). Every path is confined
// to the workbench of the current app as the UI's file viewer does
// (internal/workfiles), also against a symlink swapped in after the check.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trustant/trustant/internal/workfiles"
)

const (
	mcpMaxFileSize      = 5 << 20 // files_read and files_write: source files, not assets
	mcpMaxListEntries   = 2000
	mcpMaxSearchMatches = 200
	mcpMaxMatchLength   = 300
)

// mcpReadOnlyTop are the top-level entries Trustant owns (spec/13-gitignore.md):
// a change would be overwritten, or break the app's MCP and env wiring.
var mcpReadOnlyTop = map[string]bool{
	".git": true, ".acp-data": true, "node_modules": true, ".mcp.json": true,
	".env": true, ".env.production": true, ".openserverless-contract.md": true,
	"claude.md": true, ".claude": true,
}

// mcpPathParts splits a cleaned relative path, lower case: the workbench can be
// on a file system that ignores case (macOS).
func mcpPathParts(rel string) []string {
	return strings.Split(strings.ToLower(path.Clean(filepath.ToSlash(rel))), "/")
}

func mcpReadOnly(rel string) bool { return mcpReadOnlyTop[mcpPathParts(rel)[0]] }

// mcpPrivate reports the files whose content must not reach the model by
// accident: every .env with values in it, the Git database and the transcripts
// of the assistant. They are listed, never read or searched. .env.dist and
// .env.shared hold names and pointers only.
//
// This is not a sandbox: a function the agent deploys can read its variables.
func mcpPrivate(rel string) bool {
	parts := mcpPathParts(rel)
	if parts[0] == ".git" || parts[0] == ".acp-data" {
		return true
	}
	switch name := parts[len(parts)-1]; name {
	case ".env.dist", ".env.shared", ".env.example":
		return false
	default:
		return name == ".env" || strings.HasPrefix(name, ".env.")
	}
}

// resolveMCPPath returns where rel really is below root, as a slash-separated
// path: through any symlink, so one cannot give a protected file another name.
func resolveMCPPath(root, rel string) (string, error) {
	target, err := workfiles.ResolveWorkbenchPath(root, rel)
	if err != nil {
		return "", fmt.Errorf("%s: %w", rel, err)
	}
	inside, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(inside) {
		return "", fmt.Errorf("%s: %w", rel, workfiles.ErrInvalidPath)
	}
	inside = filepath.ToSlash(inside)
	if _, err := os.Lstat(target); os.IsNotExist(err) && path.Dir(inside) != "." {
		// workfiles.ResolveWorkbenchPath leaves the folders of a missing file unresolved.
		parent, err := resolveMCPPath(root, path.Dir(inside))
		if err != nil {
			return "", err
		}
		return path.Join(parent, path.Base(inside)), nil
	}
	return inside, nil
}

type mcpListArgs struct {
	Path      string `json:"path,omitempty" jsonschema:"relative directory to list (default: the app root)"`
	Recursive bool   `json:"recursive,omitempty" jsonschema:"list the whole tree below path"`
}

type mcpReadArgs struct {
	Path   string `json:"path" jsonschema:"path relative to the app root"`
	Offset int    `json:"offset,omitempty" jsonschema:"first line to return, from 1"`
	Limit  int    `json:"limit,omitempty" jsonschema:"how many lines to return"`
}

type mcpWriteArgs struct {
	Path    string `json:"path" jsonschema:"path relative to the app root; parent folders are created"`
	Content string `json:"content" jsonschema:"the full new file content"`
	Base64  bool   `json:"base64,omitempty" jsonschema:"content is base64 (binary files)"`
	Deploy  *bool  `json:"deploy,omitempty" jsonschema:"under packages/: deploy the function after writing (default true)"`
}

type mcpDeleteArgs struct {
	Path      string `json:"path" jsonschema:"path relative to the app root"`
	Recursive bool   `json:"recursive,omitempty" jsonschema:"delete a non-empty folder"`
}

type mcpSearchArgs struct {
	Pattern string `json:"pattern" jsonschema:"text to find (a regular expression when regex is true)"`
	Path    string `json:"path,omitempty" jsonschema:"only search under this relative directory"`
	Regex   bool   `json:"regex,omitempty" jsonschema:"treat pattern as a Go regular expression"`
}

// withMCPApp gives an operation the ready current app and its real root. The app
// is read once: a concurrent app_select must not split one call over two apps.
func withMCPApp(ctx context.Context, operation func(app, root string) (any, error)) (any, error) {
	app, err := mcpInit.ready(ctx)
	if err != nil {
		return nil, err
	}
	root, err := mcpAppRoot(app)
	if err != nil {
		return nil, err
	}
	return operation(app, root)
}

func registerMCPFileTools(server *mcp.Server) {
	addMCPTool(server, &mcp.Tool{Name: "files_list", Annotations: mcpReadOnlyTool(), Description: "List the current app's files and folders with their size (dependencies, build output and .git are skipped)."},
		func(ctx context.Context, in mcpListArgs) (any, error) {
			return withMCPApp(ctx, func(_, root string) (any, error) { return mcpListFiles(root, in) })
		})
	addMCPTool(server, &mcp.Tool{Name: "files_read", Annotations: mcpReadOnlyTool(), Description: "Read a file of the current app: text, by lines with offset and limit, or a binary file as base64 (1 MB max)."},
		func(ctx context.Context, in mcpReadArgs) (any, error) {
			return withMCPApp(ctx, func(_, root string) (any, error) { return mcpReadFile(root, in) })
		})
	addMCPTool(server, &mcp.Tool{Name: "files_search", Annotations: mcpReadOnlyTool(), Description: "Search the current app's text files; returns path:line: text matches (max 200)."},
		func(ctx context.Context, in mcpSearchArgs) (any, error) {
			return withMCPApp(ctx, func(_, root string) (any, error) { return mcpSearchFiles(ctx, root, in) })
		})
	addMCPTool(server, &mcp.Tool{Name: "files_write", Description: "Create or overwrite a file of the current app (5 MB max). A file under packages/ is a function: it is deployed at once and the result gives its URL (deploy:false skips it). Generated files (.mcp.json, .env, CLAUDE.md, ...), .git and node_modules are read-only; in AGENTS.md and .gitignore the block managed by Trustant is always preserved."},
		func(ctx context.Context, in mcpWriteArgs) (any, error) {
			return withMCPApp(ctx, func(app, root string) (any, error) {
				rel, size, err := mcpWriteFile(root, in)
				if err != nil {
					return nil, err
				}
				done := fmt.Sprintf("wrote %s (%d bytes)", rel, size)
				if in.Deploy != nil && !*in.Deploy {
					return done, nil
				}
				report, err := deployAfterChange(ctx, app, root, rel)
				return afterChange(done, frontendReminder(rel, report), err)
			})
		})
	addMCPTool(server, &mcp.Tool{Name: "files_delete", Description: "Delete a file (or, with recursive, a folder) of the current app. Deleting a whole function undeploys it; deleting one file of a multi-file function redeploys it."},
		func(ctx context.Context, in mcpDeleteArgs) (any, error) {
			return withMCPApp(ctx, func(app, root string) (any, error) {
				before := listActions(root)
				rel, err := mcpDeleteFile(root, in)
				if err != nil {
					return nil, err
				}
				report, err := undeployAfterDelete(ctx, app, root, rel, before)
				return afterChange("deleted "+rel, frontendReminder(rel, report), err)
			})
		})
}

// frontendReminder tells the agent to show the user a change of the frontend.
func frontendReminder(rel, report string) string {
	if report == "" && changesFrontend(rel) {
		return mcpAppReminder
	}
	return report
}

// afterChange joins what happened to the file and what happened to its function:
// the file stays changed when the deploy fails, and the agent must know both.
func afterChange(done, report string, err error) (any, error) {
	if report != "" {
		done += "\n" + report
	}
	if err != nil {
		return nil, fmt.Errorf("%s\n%w", done, err)
	}
	return done, nil
}

func mcpListFiles(root string, in mcpListArgs) (any, error) {
	start, err := resolveMCPPath(root, in.Path)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(root, filepath.FromSlash(start))
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder of the app", in.Path)
	}
	files, truncated := []workfiles.FileEntry{}, false
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == base {
			return nil
		}
		if d.IsDir() && workfiles.SkippedDirs[d.Name()] {
			return fs.SkipDir
		}
		if len(files) >= mcpMaxListEntries {
			truncated = true
			return fs.SkipAll
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := workfiles.FileEntry{Path: filepath.ToSlash(rel), Dir: d.IsDir()}
		if info, err := d.Info(); err == nil && !d.IsDir() {
			entry.Size = info.Size()
		}
		files = append(files, entry)
		if d.IsDir() && !in.Recursive {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"files": files, "truncated": truncated}, nil
}

func mcpReadFile(root string, in mcpReadArgs) (any, error) {
	rel, err := resolveMCPPath(root, in.Path)
	if err != nil {
		return nil, err
	}
	if mcpPrivate(in.Path) || mcpPrivate(rel) {
		return nil, fmt.Errorf("%s is private (credentials, Git data or assistant sessions) and cannot be read: .env.dist lists the app's variables", in.Path)
	}
	data, err := workfiles.ReadWorkbenchFile(root, rel, mcpMaxFileSize)
	switch {
	case os.IsNotExist(err):
		return nil, fmt.Errorf("%s: not found", in.Path)
	case errors.Is(err, workfiles.ErrWorkbenchNotRegular):
		return nil, fmt.Errorf("%s is not a file: use files_list for a folder", in.Path)
	case errors.Is(err, workfiles.ErrWorkbenchFileTooLarge):
		return nil, fmt.Errorf("%s is larger than %d bytes", in.Path, mcpMaxFileSize)
	case err != nil:
		return nil, err
	}
	if workfiles.IsBinary(data) {
		if len(data) > workfiles.MaxViewableFileSize {
			return nil, fmt.Errorf("%s is a binary file larger than %d bytes", in.Path, workfiles.MaxViewableFileSize)
		}
		return map[string]any{"path": rel, "base64": base64.StdEncoding.EncodeToString(data), "size": len(data)}, nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	lines = lines[min(max(in.Offset-1, 0), len(lines)):]
	if in.Limit > 0 {
		lines = lines[:min(in.Limit, len(lines))]
	}
	text := strings.Join(lines, "")
	if len(text) > workfiles.MaxViewableFileSize {
		return nil, fmt.Errorf("%s: more than %d bytes of text, read it in parts with offset and limit", in.Path, workfiles.MaxViewableFileSize)
	}
	return text, nil
}

// mcpWriteFile returns the path it wrote and the size.
func mcpWriteFile(root string, in mcpWriteArgs) (string, int, error) {
	// Both names are checked: the one given and the one a symlinked folder
	// leads to.
	rel, err := resolveMCPPath(root, in.Path)
	if err != nil {
		return "", 0, err
	}
	if mcpReadOnly(in.Path) || mcpReadOnly(rel) {
		return "", 0, fmt.Errorf("%s is managed by Trustant and read-only", in.Path)
	}
	content := []byte(in.Content)
	if in.Base64 {
		if content, err = base64.StdEncoding.DecodeString(in.Content); err != nil {
			return "", 0, fmt.Errorf("content is not base64: %w", err)
		}
	}
	if len(content) > mcpMaxFileSize {
		return "", 0, fmt.Errorf("content exceeds %d bytes", mcpMaxFileSize)
	}
	switch strings.ToLower(rel) {
	case "agents.md":
		content = []byte(mergeManagedAppAgents(string(content)))
	case ".gitignore":
		content = []byte(mergeManagedGitignore(string(content)))
	}
	// A FIFO or a device the app created would block the open.
	if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(in.Path))); err == nil && !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s is not a regular file", in.Path)
	}
	confined, err := os.OpenRoot(root)
	if err != nil {
		return "", 0, err
	}
	defer confined.Close()
	if err := confined.MkdirAll(filepath.Dir(filepath.FromSlash(rel)), 0o755); err != nil {
		return "", 0, fmt.Errorf("%s: %w", in.Path, err)
	}
	if err := workfiles.WriteWorkbenchFile(root, rel, content, 0o644); err != nil {
		return "", 0, fmt.Errorf("%s: %w", in.Path, err)
	}
	return rel, len(content), nil
}

// mcpDeleteFile deletes the entry itself, a symlink included, never its target.
func mcpDeleteFile(root string, in mcpDeleteArgs) (string, error) {
	if _, err := workfiles.ResolveWorkbenchPath(root, in.Path); err != nil {
		return "", fmt.Errorf("%s: %w", in.Path, err)
	}
	named := path.Clean(filepath.ToSlash(in.Path))
	parent, err := resolveMCPPath(root, path.Dir(named))
	if err != nil {
		return "", err
	}
	rel := path.Join(parent, path.Base(named))
	if rel == "." {
		return "", errors.New("the app root cannot be deleted")
	}
	if mcpReadOnly(rel) || strings.EqualFold(rel, "AGENTS.md") || strings.EqualFold(rel, ".gitignore") {
		return "", fmt.Errorf("%s is managed by Trustant and cannot be deleted", in.Path)
	}
	confined, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer confined.Close()
	local := filepath.FromSlash(rel)
	if _, err := confined.Lstat(local); err != nil {
		return "", fmt.Errorf("%s: not found", in.Path)
	}
	if in.Recursive {
		err = confined.RemoveAll(local)
	} else {
		err = confined.Remove(local)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", in.Path, err)
	}
	return rel, nil
}

func mcpSearchFiles(ctx context.Context, root string, in mcpSearchArgs) (any, error) {
	if in.Pattern == "" {
		return nil, errors.New("pattern is required")
	}
	match := func(line string) bool { return strings.Contains(line, in.Pattern) }
	if in.Regex {
		re, err := regexp.Compile(in.Pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid regex: %w", err)
		}
		match = re.MatchString
	}
	start, err := resolveMCPPath(root, in.Path)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(root, filepath.FromSlash(start))
	matches, truncated := []string{}, false
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if (path != base && workfiles.SkippedDirs[d.Name()]) || (path != root && mcpPrivate(rel)) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || mcpPrivate(rel) {
			return nil
		}
		data, err := workfiles.ReadWorkbenchFile(root, rel, workfiles.MaxViewableFileSize)
		if err != nil || workfiles.IsBinary(data) {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !match(line) {
				continue
			}
			if len(matches) >= mcpMaxSearchMatches {
				truncated = true
				return fs.SkipAll
			}
			if len(line) > mcpMaxMatchLength {
				line = strings.ToValidUTF8(line[:mcpMaxMatchLength], "") + "..."
			}
			matches = append(matches, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), i+1, line))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"matches": matches, "truncated": truncated}, nil
}
