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
	"regexp"
	"strings"
	"testing"
)

// WHY: models copy these examples into apps. A key taken from the request and
// handed to S3 unchecked lets any caller of the action read or delete every
// file of the app's private bucket.
func TestUseTikaSkillChecksDocumentKeys(t *testing.T) {
	skill, err := bundledSkills.ReadFile("skills/use-tika/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(skill), "\r\n", "\n")
	fromRequest := regexp.MustCompile(`args(\.get\(|\[)"(key|name)"`)
	s3Call := regexp.MustCompile(`\.(get|put|delete|head|copy)_object\(.*\bKey=(\w+)`)
	calls := map[string]bool{}
	for _, block := range regexp.MustCompile("(?s)```python\n(.*?)```").FindAllStringSubmatch(text, -1) {
		for _, function := range strings.Split(block[1], "\ndef ") {
			for _, line := range strings.Split(function, "\n") {
				for _, at := range fromRequest.FindAllStringIndex(line, -1) {
					before := line[:at[0]]
					checked := strings.HasSuffix(before, "document_key(") || strings.HasSuffix(before, "upload_key(")
					if !checked && strings.TrimSpace(line) != `if args.get("key"):` {
						t.Errorf("unchecked key or file name from the request: %s", strings.TrimSpace(line))
					}
				}
				if !strings.Contains(line, "_object(") {
					continue
				}
				call := s3Call.FindStringSubmatch(line)
				if call == nil {
					t.Errorf("S3 call without a key variable: %s", strings.TrimSpace(line))
					continue
				}
				calls[call[1]] = true
				checked := regexp.MustCompile(`(?m)^\s+` + call[2] + ` = (document|upload)_key\(`)
				if !checked.MatchString(function) {
					t.Errorf("unchecked key handed to S3: %s", strings.TrimSpace(line))
				}
			}
		}
	}
	for _, want := range []string{"get", "put", "delete"} {
		if !calls[want] {
			t.Errorf("use-tika lacks a %s_object example", want)
		}
	}
	for _, want := range []string{"def document_key(key):", "def upload_key(name):"} {
		if !strings.Contains(text, want) {
			t.Errorf("use-tika lacks %q", want)
		}
	}
}
