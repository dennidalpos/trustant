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

//go:build unix

package workfiles

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A FIFO in the workbench must be refused, not read: reading one with no
// writer blocks the handler forever.
func TestFilesRejectsFIFO(t *testing.T) {
	name, workbench := newFilesWorkbench(t)
	if err := syscall.Mkfifo(filepath.Join(workbench, "src", "pipe"), 0644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- getFiles(t, "/api/files/"+name+"?path=src/pipe") }()
	select {
	case rec := <-done:
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Not a file") {
			t.Fatalf("status = %d body %q, want 400 Not a file", rec.Code, rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO blocked the handler")
	}
}
