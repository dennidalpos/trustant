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

package progress

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// OPS_PASSWORD is user-supplied and must never reach the stream.
func TestProgressRedactsPassword(t *testing.T) {
	const secret = "sup3r-s3cret-pw"
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/api/publish/remote", nil)
	request.Header.Set("Accept", "text/event-stream")
	writer, _ := PrepareResponseWriter(recorder, request, 6, "streaming is not supported")
	RedactSecrets(writer, secret)

	ReportOutput(writer, "ops ide login --password "+secret)
	Report(writer, 5, "logging in as "+secret)
	var sink bytes.Buffer
	stream := newProgressOutputWriter(writer, &sink)
	stream.Write([]byte("echoed " + secret + "\n"))
	if err := json.NewEncoder(writer).Encode(map[string]string{"error": "Login failed", "output": "trace " + secret}); err != nil {
		t.Fatal(err)
	}

	if body := recorder.Body.String(); strings.Contains(body, secret) {
		t.Fatalf("password leaked into publish stream: %s", body)
	}
}

func TestOutputWriterStreamsLinesAndAccumulates(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/api/publish/push", nil)
	request.Header.Set("Accept", "text/event-stream")
	writer, _ := PrepareResponseWriter(recorder, request, 3, "streaming is not supported")

	var sink bytes.Buffer
	stream := newProgressOutputWriter(writer, &sink)
	// A line split across writes must be emitted once, whole.
	stream.Write([]byte("first line\nsecond "))
	stream.Write([]byte("line\ntrailing without newline"))
	stream.flush()

	body := recorder.Body.String()
	for _, expected := range []string{"\"line\":\"first line\"", "\"line\":\"second line\"", "\"line\":\"trailing without newline\""} {
		if !strings.Contains(body, expected) {
			t.Errorf("stream does not contain %q: %s", expected, body)
		}
	}
	if strings.Count(body, "event: output") != 3 {
		t.Errorf("expected 3 output events, got %d: %s", strings.Count(body, "event: output"), body)
	}
	// The buffer still holds everything for the terminal payload.
	if got := sink.String(); got != "first line\nsecond line\ntrailing without newline" {
		t.Errorf("accumulated output = %q", got)
	}
}
