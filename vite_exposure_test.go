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

func TestExposedListeners(t *testing.T) {
	for output, want := range map[string]bool{
		"":                                      false,
		"p1\nf20\nn127.0.0.1:5173\n":            false,
		"p1\nf20\nn[::1]:5173\n":                false,
		"p1\nf20\nn*:5173\n":                    true,
		"p1\nf20\nn0.0.0.0:5173\n":              true,
		"p1\nf20\nn[::]:5173\n":                 true,
		"p1\nn127.0.0.1:5173\nn10.0.0.2:5173\n": true,
	} {
		if got := exposedListeners(output); got != want {
			t.Errorf("exposedListeners(%q) = %v, want %v", output, got, want)
		}
	}
}

// The launch warning must reach the editor as a banner, not as a native alert
// that holds the navigation and blocks automated browsers.
func TestLaunchWarningIsABannerInTheEditor(t *testing.T) {
	list, err := os.ReadFile("web/applist.html")
	if err != nil {
		t.Fatalf("read applist.html: %s", err)
	}
	launch := string(list)
	launch = launch[strings.Index(launch, "async function launchApp(name)"):]
	launch = launch[:strings.Index(launch, "function configureApp(name)")]
	if strings.Contains(launch, "alert(") {
		t.Error("launchApp shows the warning with alert() again")
	}
	if !strings.Contains(launch, "sessionStorage.setItem(LAUNCH_WARNING_KEY, JSON.stringify({ app: name, warning: data.warning }))") {
		t.Error("launchApp no longer hands the warning to the editor")
	}
	if !strings.Contains(launch, "sessionStorage.removeItem(LAUNCH_WARNING_KEY)") {
		t.Error("a launch without a warning no longer clears an old one")
	}

	editor, err := os.ReadFile("web/app.html")
	if err != nil {
		t.Fatalf("read app.html: %s", err)
	}
	page := string(editor)
	for _, want := range []string{
		"const LAUNCH_WARNING_KEY = 'trustant.launchWarning';",
		`id="launchWarning"`,
		`id="launchWarningText"`,
		"stored.app !== appName",
		"sessionStorage.removeItem(LAUNCH_WARNING_KEY)",
		"showLaunchWarning();",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("app.html no longer contains %q", want)
		}
	}
	if !strings.Contains(string(list), "const LAUNCH_WARNING_KEY = 'trustant.launchWarning';") {
		t.Error("applist.html and app.html no longer share the storage key")
	}
}
