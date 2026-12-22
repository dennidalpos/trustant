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
	"strings"
	"testing"
)

// WHY: the action runtime ships an orjson with open advisories and no fix,
// reached through pymilvus JSON and dynamic fields and through LangSmith
// tracing. Keep the interim rule in the instructions and the bundled recipe
// compliant until the runtime drops it; remove this test with the rule.
func TestMilvusOrjsonGuidance(t *testing.T) {
	for _, want := range []string{
		"Temporary Milvus rule",
		"`DataType.JSON`",
		"create_schema(enable_dynamic_field=False)",
		"standard `json` module",
		"LangSmith tracing off",
	} {
		if !strings.Contains(openserverlessInstructionsMd, want) {
			t.Errorf("openserverless-instructions.md lacks %q", want)
		}
	}
	skill, err := bundledSkills.ReadFile("skills/use-tika/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(skill), "create_schema(auto_id=True, enable_dynamic_field=False)") {
		t.Error("use-tika must turn Milvus dynamic fields off")
	}
	if strings.Contains(string(skill), "DataType.JSON") {
		t.Error("use-tika must not use a Milvus JSON field")
	}
}
