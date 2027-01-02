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
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// codexDocBudget is Codex's project_doc_max_bytes. Its default, 32768, is less
// than the AGENTS.md of an app, which Codex then reads only in part.
const codexDocBudget = 262144

// ensureCodexReadsInstructions raises the instruction budget in Codex's home:
// CODEX_HOME, which TruACP inherits, or ~/.codex. A failure is only logged: an
// app opens without Codex too.
func ensureCodexReadsInstructions() {
	home := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			log.Printf("codex: no home directory: %s", err)
			return
		}
		home = filepath.Join(userHome, ".codex")
	}
	if err := ensureCodexDocBudget(home); err != nil {
		log.Printf("codex: cannot raise the instruction budget: %s", err)
	}
}

// ensureCodexDocBudget adds project_doc_max_bytes to config.toml when the file
// does not set it anywhere: a value of the user stays. The key goes first, because
// a top-level key must come before any table.
// (Ported from upstream d36e1204 and 4b645e4e.)
func ensureCodexDocBudget(home string) error {
	path := filepath.Join(home, "config.toml")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") && strings.Contains(line, "project_doc_max_bytes") {
			return nil
		}
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	return os.WriteFile(path, fmt.Appendf(nil, "project_doc_max_bytes = %d\n%s", codexDocBudget, data), 0600)
}
