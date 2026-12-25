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

// Package buildinfo reads the version, build and branch that _build.txt records.
package buildinfo

import (
	"log"
	"os/exec"
	"strings"
)

// Version info parsed from _build.txt
var (
	Version   string
	Build     string
	Branch    string
	Stream    string
	GitBranch = currentGitBranch
)

func currentGitBranch() string {
	output, err := exec.Command("git", "branch", "--show-current").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

// Parse parses the embedded _build.txt content
func Parse(content string) {
	Version = ""
	Build = ""
	Branch = ""
	Stream = ""
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Version:") {
			Version = strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
		} else if strings.HasPrefix(line, "Build:") {
			Build = strings.TrimSpace(strings.TrimPrefix(line, "Build:"))
		} else if strings.HasPrefix(line, "Branch:") {
			Branch = strings.TrimSpace(strings.TrimPrefix(line, "Branch:"))
		} else if strings.HasPrefix(line, "Stream:") {
			Stream = strings.TrimSpace(strings.TrimPrefix(line, "Stream:"))
		}
	}
	// "detached" is what the build scripts record for a checkout with no branch
	// (CI builds a tag); it names nothing, so it is not shown.
	if Branch == "detached" {
		Branch = ""
	}
	if Stream == "detached" {
		Stream = ""
	}
	// Development builds produced by air embed the last release metadata. When
	// Branch/Stream are absent, show the mounted repository's active branch so
	// the UI identifies the source tree actually being served. Release builds
	// always carry explicit values and never need this fallback.
	if Branch == "" {
		Branch = GitBranch()
	}
	if Stream == "" {
		Stream = Branch
	}
	log.Printf("Version: %s, Build: %s, Branch: %s, Stream: %s", Version, Build, Branch, Stream)
}
