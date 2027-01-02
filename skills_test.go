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
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

func setSkillsTestEnv(t *testing.T, defaultRepo, allowed string) {
	t.Helper()
	originalDefault, originalWorkbench := settings.OpsSkills, settings.WorkbenchDir
	settings.OpsSkills = defaultRepo
	settings.WorkbenchDir = t.TempDir()
	t.Setenv("OPS_SKILLS_ALLOWED", allowed)
	t.Cleanup(func() { settings.OpsSkills, settings.WorkbenchDir = originalDefault, originalWorkbench })
}

func TestCheckSkillsSource(t *testing.T) {
	setSkillsTestEnv(t, "trustable-ai/skills", "team/skills, Other/Repo")

	cases := []struct {
		name      string
		repo      string
		confirmed string
		want      error
		invalid   bool
	}{
		{"default", "trustable-ai/skills", "", nil, false},
		{"default case-insensitive", "Trustable-AI/Skills", "", nil, false},
		{"allow-listed", "team/skills", "", nil, false},
		{"allow-listed with spaces", "other/repo", "", nil, false},
		{"unlisted needs confirmation", "evil/skills", "", errSkillsSourceNotConfirmed, false},
		{"unlisted wrong confirmation", "evil/skills", "team/skills", errSkillsSourceNotConfirmed, false},
		{"unlisted confirmed", "evil/skills", "evil/skills", nil, false},
		{"option-like value", "--upload-pack=x/y", "--upload-pack=x/y", nil, true},
		{"url instead of owner/name", "https://evil.example/x", "https://evil.example/x", nil, true},
		{"empty", "", "", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkSkillsSource(tc.repo, tc.confirmed)
			switch {
			case tc.invalid:
				if err == nil || errors.Is(err, errSkillsSourceNotConfirmed) {
					t.Fatalf("checkSkillsSource(%q) = %v, want validation error", tc.repo, err)
				}
			case !errors.Is(err, tc.want) || (tc.want == nil && err != nil):
				t.Fatalf("checkSkillsSource(%q, %q) = %v, want %v", tc.repo, tc.confirmed, err, tc.want)
			}
		})
	}
}

func TestAgentEnvCannotExtendSkillsAllowList(t *testing.T) {
	setSkillsTestEnv(t, "trustable-ai/skills", "")
	app := "demoapp1"
	dir := filepath.Join(settings.WorkbenchDir, app)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("OPS_SKILLS=evil/skills\nOPS_SKILLS_ALLOWED=evil/skills\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := getSkillsRepo(app); got != "evil/skills" {
		t.Fatalf("getSkillsRepo = %q, want evil/skills", got)
	}
	if err := setupSkills(app, ""); !errors.Is(err, errSkillsSourceNotConfirmed) {
		t.Fatalf("setupSkills = %v, want errSkillsSourceNotConfirmed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".agents")); !os.IsNotExist(err) {
		t.Fatalf(".agents must not be created for an unconfirmed source: %v", err)
	}
	if ensureSkills(app) {
		t.Fatal("ensureSkills installed skills from an unconfirmed source")
	}
}

func TestSkillsUpdateRequiresConfirmationForUnlistedSource(t *testing.T) {
	setSkillsTestEnv(t, "trustable-ai/skills", "")
	app := "demoapp1"
	skills := filepath.Join(settings.WorkbenchDir, app, ".agents", "skills", "keep")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settings.WorkbenchDir, app, ".env"), []byte("OPS_SKILLS=evil/skills\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	handleSkillsUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/skills/"+app+"/update", nil), app)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error                string `json:"error"`
		Source               string `json:"source"`
		RequiresConfirmation bool   `json:"requires_confirmation"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %s", err)
	}
	if body.Source != "evil/skills" || !body.RequiresConfirmation || body.Error == "" {
		t.Fatalf("body = %+v", body)
	}
	if _, err := os.Stat(skills); err != nil {
		t.Fatalf("installed skills were removed by a refused update: %v", err)
	}

	// A confirmation for a different source does not approve this one.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/skills/"+app+"/update", strings.NewReader(`{"confirm_source":"other/skills"}`))
	handleSkillsUpdate(rec, req, app)
	if rec.Code != http.StatusConflict {
		t.Fatalf("wrong confirmation status = %d, want 409", rec.Code)
	}

	// An invalid source is a client error, not a confirmable one.
	if err := os.WriteFile(filepath.Join(settings.WorkbenchDir, app, ".env"), []byte("OPS_SKILLS=--upload-pack=x/y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	handleSkillsUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/skills/"+app+"/update", nil), app)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid source status = %d, want 400", rec.Code)
	}
}

// skillsRepoTestApp is an app on a branch that is not main, with installed
// skills and a bare origin. GitHub URLs resolve to local repositories, so a
// clone never reaches the network.
func skillsRepoTestApp(t *testing.T) (workbench, origin, github string) {
	t.Helper()
	// Not the built-in default, which is installed from the bundled copy.
	setSkillsTestEnv(t, "acme/skills", "")
	// Without an SSH key the HTTPS URL is the only one tried.
	t.Setenv("HOME", t.TempDir())
	github = t.TempDir()
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+filepath.ToSlash(github)+"/.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/")
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "t")
		t.Setenv("GIT_"+who+"_EMAIL", "t@example.test")
	}

	origin = filepath.Join(t.TempDir(), "origin.git")
	gitT(t, settings.WorkbenchDir, "init", "-q", "--bare", origin)
	workbench = filepath.Join(settings.WorkbenchDir, "demoapp1")
	gitT(t, settings.WorkbenchDir, "init", "-q", "-b", "trunk", workbench)
	gitT(t, workbench, "remote", "add", "origin", origin)
	writeFixture(t, workbench, map[string]string{".agents/skills/old/SKILL.md": "old\n"})
	gitT(t, workbench, "add", ".")
	gitT(t, workbench, "commit", "-q", "-m", "first")
	return workbench, origin, github
}

func updateSkills(app string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handleSkillsUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/skills/"+app+"/update", nil), app)
	return rec
}

func TestSkillsUpdateKeepsInstalledSkillsWhenCloneFails(t *testing.T) {
	workbench, _, _ := skillsRepoTestApp(t) // no skills repository to clone

	if rec := updateSkills("demoapp1"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workbench, ".agents", "skills", "old", "SKILL.md")); err != nil {
		t.Fatalf("a failed update removed the installed skills: %v", err)
	}
	if entries, _ := os.ReadDir(settings.WorkbenchDir); len(entries) != 1 {
		t.Fatalf("temporary clone left behind: %v", entries)
	}
}

func TestSkillsUpdateReplacesSkillsAndPushesCurrentBranch(t *testing.T) {
	workbench, origin, github := skillsRepoTestApp(t)
	source := filepath.Join(github, "acme", "skills.git")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, source, "init", "-q")
	writeFixture(t, source, map[string]string{"new/SKILL.md": "new\n"})
	gitT(t, source, "add", ".")
	gitT(t, source, "commit", "-q", "-m", "skills")

	if rec := updateSkills("demoapp1"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body.String())
	}
	skills := filepath.Join(workbench, ".agents", "skills")
	if _, err := os.Stat(filepath.Join(skills, "new", "SKILL.md")); err != nil {
		t.Fatalf("new skills missing: %v", err)
	}
	for _, gone := range []string{"old", ".git"} {
		if _, err := os.Stat(filepath.Join(skills, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still present: %v", gone, err)
		}
	}
	if got, want := gitT(t, origin, "rev-parse", "trunk"), gitT(t, workbench, "rev-parse", "HEAD"); got != want {
		t.Fatalf("origin trunk = %s, want the skills commit %s", got, want)
	}
}

// The default skills go only in an app that has none; those of a starter stay alone.
func TestLaunchInstallsTheDefaultSkillsOnlyWhereThereAreNone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   map[string]string
		install bool
	}{
		{"no folder", nil, true},
		{"empty folder", map[string]string{".agents/skills/.gitkeep": ""}, true},
		{"other files only", map[string]string{".agents/commands/run.md": "run\n"}, true},
		{"starter with its own", map[string]string{".agents/skills/mine/SKILL.md": "mine\n"}, false},
		{"not a folder", map[string]string{".agents/skills": "x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workbench, _, _ := skillsRepoTestApp(t)
			settings.OpsSkills = defaultOpsSkills
			agents := filepath.Join(workbench, ".agents")
			if err := os.RemoveAll(agents); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, workbench, tc.files)
			if got := ensureSkills("demoapp1"); got != tc.install {
				t.Fatalf("ensureSkills = %t, want %t", got, tc.install)
			}
			if _, err := os.Stat(filepath.Join(agents, "skills", "use-tika", "SKILL.md")); (err == nil) != tc.install {
				t.Errorf("default skills: %v, want installed %t", err, tc.install)
			}
			for name, want := range tc.files {
				if got, err := os.ReadFile(filepath.Join(workbench, name)); !strings.HasSuffix(name, ".gitkeep") && (err != nil || string(got) != want) {
					t.Errorf("%s = %q, %v", name, got, err)
				}
			}
			if ensureSkills("demoapp1") {
				t.Error("a second launch installed them again")
			}
		})
	}
}

func TestSkillsUpdateInstallsBundledSkillsForTheDefaultSource(t *testing.T) {
	workbench, origin, _ := skillsRepoTestApp(t) // GitHub has no repository: a clone would fail
	settings.OpsSkills = defaultOpsSkills

	if rec := updateSkills("demoapp1"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", rec.Code, rec.Body.String())
	}
	skills := filepath.Join(workbench, ".agents", "skills")
	for _, name := range []string{"use-tika", "use-imap", "use-database", "use-postgresql"} {
		want, err := os.ReadFile(filepath.Join("skills", name, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(skills, name, "SKILL.md"))
		if err != nil || string(got) != string(want) {
			t.Fatalf("%s: installed copy differs from skills/ (err %v)", name, err)
		}
	}
	for _, name := range []string{"LICENSE", ".gitattributes"} {
		if _, err := os.Stat(filepath.Join(skills, name)); err != nil {
			t.Fatalf("%s of the bundled skills missing: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(skills, "old")); !os.IsNotExist(err) {
		t.Fatalf("old skills still present: %v", err)
	}
	if got, want := gitT(t, origin, "rev-parse", "trunk"), gitT(t, workbench, "rev-parse", "HEAD"); got != want {
		t.Fatalf("origin trunk = %s, want the skills commit %s", got, want)
	}
}

func TestBundledSkillsMatchTheVendoredFolder(t *testing.T) {
	var vendored []string
	if err := filepath.WalkDir("skills", func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			vendored = append(vendored, filepath.ToSlash(path))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range vendored {
		if _, err := bundledSkills.ReadFile(path); err != nil {
			t.Errorf("%s is not embedded: %v", path, err)
		}
	}
}

func TestSkillsResponseMarksTheBundledSource(t *testing.T) {
	workbench, _, _ := skillsRepoTestApp(t)
	settings.OpsSkills = defaultOpsSkills
	for _, tc := range []struct {
		env     string
		source  string
		bundled bool
	}{
		{"", defaultOpsSkills, true},
		{"OPS_SKILLS=team/skills\n", "team/skills", false},
	} {
		if err := os.WriteFile(filepath.Join(workbench, ".env"), []byte(tc.env), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		handleSkills(rec, httptest.NewRequest(http.MethodGet, "/api/skills/demoapp1", nil))
		var got SkillsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("status %d: %v", rec.Code, err)
		}
		if got.Source != tc.source || got.Bundled != tc.bundled {
			t.Fatalf("source = %q, bundled = %v; want %q, %v", got.Source, got.Bundled, tc.source, tc.bundled)
		}
	}
}
