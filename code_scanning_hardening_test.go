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

// Process groups and PTYs exist only on Unix, where Trustant runs.

//go:build !windows

package main

import (
	"testing"

	"github.com/trustant/trustant/internal/apprepo"
)

func TestOllamaTagsURLAcceptsOnlyPlainHTTPEndpoints(t *testing.T) {
	good := map[string]string{
		"http://127.0.0.1:11434":      "http://127.0.0.1:11434/api/tags",
		"https://ollama.lan:8443/":    "https://ollama.lan:8443/api/tags",
		" http://172.27.224.1:11434 ": "http://172.27.224.1:11434/api/tags",
	}
	for in, want := range good {
		got, err := ollamaTagsURL(in)
		if err != nil || got != want {
			t.Errorf("ollamaTagsURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "file:///etc/passwd", "gopher://host", "ftp://host", "//host", "http://",
		"http://user:pw@host:11434", "http://host:11434?x=1", "http://host:11434#frag", "http://[::1",
	} {
		if got, err := ollamaTagsURL(in); err == nil {
			t.Errorf("ollamaTagsURL(%q) = %q, want an error", in, got)
		}
	}
}

func TestLovableBranchAndRepoCannotBeReadAsGitOptions(t *testing.T) {
	for _, b := range []string{"-x", "--upload-pack=evil", "-", "a..b", "feature/", "x.lock", "a b", "a;b"} {
		if validLovableBranch(b) {
			t.Errorf("validLovableBranch(%q) = true", b)
		}
	}
	for _, b := range []string{"main", "feature/login-2", "release_1.2", ".hidden"} {
		if !validLovableBranch(b) {
			t.Errorf("validLovableBranch(%q) = false", b)
		}
	}
	for _, r := range []string{"-oProxyCommand=x/repo", "--help/x", "a/b/c", "owner/", "/repo"} {
		if apprepo.RepoPattern.MatchString(r) {
			t.Errorf("repoPattern accepted %q", r)
		}
	}
	for _, r := range []string{"owner/repo", "_o/r.js", "Own-er/.github"} {
		if !apprepo.RepoPattern.MatchString(r) {
			t.Errorf("repoPattern rejected %q", r)
		}
	}
	if _, err := importLovableIntoWorkspace("/nonexistent", "--upload-pack=evil", "labtestapp"); err == nil {
		t.Error("importLovableIntoWorkspace accepted an option-like branch")
	}
	if _, err := importLovableIntoWorkspace("/nonexistent", "main", "../escape"); err == nil {
		t.Error("importLovableIntoWorkspace accepted an invalid app name")
	}
}
