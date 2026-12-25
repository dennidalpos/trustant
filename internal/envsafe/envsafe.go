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

// Package envsafe checks and edits the lines of .env-style files and process
// environments.
package envsafe

import (
	"fmt"
	"regexp"
	"strings"
)

// CheckEnvField rejects characters that would end a line in a .env-style file.
// Every writer of those files serializes `name=value\n`, so a newline, carriage
// return or NUL inside a name, value or pattern would add lines the validation
// in front of the writer never saw.
func CheckEnvField(kind, value string) error {
	if strings.ContainsAny(value, "\n\r\x00") {
		return fmt.Errorf("%s must not contain line breaks or NUL characters", kind)
	}
	return nil
}

// WithoutAuthEnvironment drops every TRUSTANT_AUTH_* entry.
func WithoutAuthEnvironment(environment []string) []string {
	filtered := make([]string, 0, len(environment))
	for _, entry := range environment {
		if !strings.HasPrefix(entry, "TRUSTANT_AUTH_") {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

// CheckEnvName also requires a name a shell and a .env file will accept.
func CheckEnvName(name string) error {
	if !NamePattern.MatchString(name) {
		return fmt.Errorf("invalid variable name %q", name)
	}
	return nil
}

// NamePattern is what a shell and a .env file will accept.
var NamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func EnvName(entry string) string {
	if index := strings.IndexByte(entry, '='); index >= 0 {
		return entry[:index]
	}
	return entry
}

func SetEnvValue(environment []string, key, value string) []string {
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if EnvName(entry) != key {
			result = append(result, entry)
		}
	}
	return append(result, key+"="+value)
}
