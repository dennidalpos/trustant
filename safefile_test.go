package main

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trustant/trustant/internal/settings"
)

// symlinkFixture prepares a workbench app plus a file outside it that must
// never be modified through the app directory.
func symlinkFixture(t *testing.T) (appDir, outside string) {
	t.Helper()
	old := settings.WorkbenchDir
	settings.WorkbenchDir = t.TempDir()
	t.Cleanup(func() { settings.WorkbenchDir = old })
	appDir = filepath.Join(settings.WorkbenchDir, "demoapp1")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", appDir, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git unavailable: %v %s", err, out)
	}
	outside = filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	return appDir, outside
}

func TestHandleMemoryDoesNotFollowSymlink(t *testing.T) {
	appDir, outside := symlinkFixture(t)
	if err := os.Symlink(outside, filepath.Join(appDir, "AGENTS.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rec := httptest.NewRecorder()
	handleMemory(rec, httptest.NewRequest("POST", "/api/memory/demoapp1", strings.NewReader(`{"content":"pwned"}`)))
	if got, _ := os.ReadFile(outside); string(got) != "original" {
		t.Fatalf("target outside the workbench was overwritten: %q", got)
	}
	if rec.Code == http.StatusOK {
		t.Fatalf("expected an error status, got %d", rec.Code)
	}
}

func TestHandleUploadDoesNotFollowSymlink(t *testing.T) {
	appDir, outside := symlinkFixture(t)
	if err := os.MkdirAll(filepath.Join(appDir, "upload"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(appDir, "upload", "x.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("name", "demoapp1")
	fw, _ := mw.CreateFormFile("file", "x.txt")
	_, _ = fw.Write([]byte("pwned"))
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/api/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	handleUpload(rec, req)
	if got, _ := os.ReadFile(outside); string(got) != "original" {
		t.Fatalf("target outside the workbench was overwritten: %q", got)
	}
	if rec.Code == http.StatusOK {
		t.Fatalf("expected an error status, got %d", rec.Code)
	}
}

func TestHandleMemoryGetDoesNotReadThroughEscapingSymlink(t *testing.T) {
	appDir, outside := symlinkFixture(t)
	if err := os.Symlink(outside, filepath.Join(appDir, "AGENTS.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rec := httptest.NewRecorder()
	handleMemory(rec, httptest.NewRequest("GET", "/api/memory/demoapp1", nil))
	if strings.Contains(rec.Body.String(), "original") {
		t.Fatalf("content outside the workbench was disclosed: %q", rec.Body.String())
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandleMemoryGetFollowsSymlinkInsideWorkbench(t *testing.T) {
	appDir, _ := symlinkFixture(t)
	if err := os.WriteFile(filepath.Join(appDir, "NOTES.md"), []byte("inside notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("NOTES.md", filepath.Join(appDir, "AGENTS.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rec := httptest.NewRecorder()
	handleMemory(rec, httptest.NewRequest("GET", "/api/memory/demoapp1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "inside notes") {
		t.Fatalf("status %d body %q, want the linked file inside the workbench", rec.Code, rec.Body.String())
	}
}

func TestHandleMemoryGetMissingFileIsEmpty(t *testing.T) {
	symlinkFixture(t)
	rec := httptest.NewRecorder()
	handleMemory(rec, httptest.NewRequest("GET", "/api/memory/demoapp1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"content":""`) {
		t.Fatalf("status %d body %q, want empty content", rec.Code, rec.Body.String())
	}
}

func TestListSkillsSkipsSkillFileOutsideWorkbench(t *testing.T) {
	appDir, outside := symlinkFixture(t)
	for _, name := range []string{"good", "evil"} {
		if err := os.MkdirAll(filepath.Join(appDir, ".agents", "skills", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(appDir, ".agents", "skills", "good", "SKILL.md"), []byte("---\nname: good\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(appDir, ".agents", "skills", "evil", "SKILL.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	skills, err := listSkills("demoapp1")
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 1 || skills[0].Name != "good" {
		t.Fatalf("skills = %+v, want only the skill inside the workbench", skills)
	}
}

func TestHandleUploadOversizedChunkedBodyIs413(t *testing.T) {
	symlinkFixture(t)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("name", "demoapp1")
	fw, _ := mw.CreateFormFile("file", "big.bin")
	_, _ = fw.Write(bytes.Repeat([]byte("x"), 4096))
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/api/upload", &body)
	req.ContentLength = -1 // chunked: only the reader can enforce the limit
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	// limitBody wraps the body the same way, with maxUploadBody as the limit.
	req.Body = http.MaxBytesReader(rec, req.Body, 1024)
	handleUpload(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
}

func TestHandleUploadMalformedFormIs400(t *testing.T) {
	symlinkFixture(t)
	req := httptest.NewRequest("POST", "/api/upload", strings.NewReader("not a form"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
	rec := httptest.NewRecorder()
	handleUpload(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
