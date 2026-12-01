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
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSSEKeepaliveWritesCommentsBetweenEventsAndStops(t *testing.T) {
	rec := httptest.NewRecorder()
	stream := &sseWriter{w: rec, flusher: rec}

	stop := stream.keepalive(10 * time.Millisecond)
	stream.send("status", "Deploying actions...")
	time.Sleep(80 * time.Millisecond)
	stop()
	stream.send("done", "ok")

	body := rec.Body.String()
	if got := strings.Count(body, ": keepalive\n\n"); got < 2 {
		t.Fatalf("expected at least 2 keepalive comments, got %d in %q", got, body)
	}
	if !strings.Contains(body, "event: status\ndata: Deploying actions...\n\n") {
		t.Fatalf("status event missing or malformed: %q", body)
	}

	// After stop no further comments are written.
	before := strings.Count(rec.Body.String(), ": keepalive")
	time.Sleep(40 * time.Millisecond)
	if after := strings.Count(rec.Body.String(), ": keepalive"); after != before {
		t.Fatalf("keepalive kept writing after stop: %d -> %d", before, after)
	}
	if !strings.HasSuffix(rec.Body.String(), "event: done\ndata: ok\n\n") {
		t.Fatalf("done event must be the last write: %q", rec.Body.String())
	}
}

func TestSSEWriterSplitsMultilineData(t *testing.T) {
	rec := httptest.NewRecorder()
	(&sseWriter{w: rec, flusher: rec}).send("error", "line one\nline two")
	if got, want := rec.Body.String(), "event: error\ndata: line one\ndata: line two\n\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
