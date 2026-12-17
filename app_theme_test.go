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
	"os"
	"strings"
	"testing"
)

func TestWorkbenchTheme(t *testing.T) {
	app, err := os.ReadFile("web/app.html")
	if err != nil {
		t.Fatalf("read web/app.html: %s", err)
	}
	src := string(app)
	headEnd := strings.Index(src, "</head>")
	if headEnd < 0 {
		t.Fatal("web/app.html has no closing head tag")
	}
	head := src[:headEnd]
	initTheme := strings.Index(head, "localStorage.getItem('trustant-theme')")
	firstStyle := strings.Index(head, `<link rel="stylesheet"`)
	if initTheme < 0 || firstStyle < 0 || initTheme > firstStyle {
		t.Error("app.html must set the saved theme in the head before its stylesheets")
	}

	topBar := strings.Index(src, `id="topBar"`)
	body := strings.Index(src, `id="workbenchBody"`)
	toggle := strings.Index(src, `id="themeBtn"`)
	if topBar < 0 || body < 0 || toggle < topBar || toggle > body {
		t.Error("#themeBtn must be in the workbench header")
	}
	for _, want := range []string{
		`class="wb-logo-light`, `class="wb-logo-dark`,
		"aria-pressed", "localStorage.setItem('trustant-theme'",
		"postMessage(\n                        { type: 'trustant-theme', theme: currentWorkbenchTheme() }, origin",
		"const chatNext = `/?theme=${encodeURIComponent(currentWorkbenchTheme())}`",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("app.html lacks theme behavior %q", want)
		}
	}

	css, err := os.ReadFile("web/trustant-ui.css")
	if err != nil {
		t.Fatalf("read web/trustant-ui.css: %s", err)
	}
	style := string(css)
	for _, want := range []string{
		`html[data-theme="dark"] {`, "--nu-paper: #141d2b", "background: #1a2332;",
		"--nu-brand: #38bdf8", "--nu-success: #2dd4bf", "#themeBtn .wb-sun",
	} {
		if !strings.Contains(style, want) {
			t.Errorf("trustant-ui.css lacks dark theme rule %q", want)
		}
	}

	spec, err := os.ReadFile("spec/3-app.md")
	if err != nil {
		t.Fatalf("read spec/3-app.md: %s", err)
	}
	if !strings.Contains(string(spec), "# Theme\n") || !strings.Contains(string(spec), "Light") || !strings.Contains(string(spec), "Dark") {
		t.Error("spec/3-app.md must describe the Light and Dark workbench theme")
	}
}
