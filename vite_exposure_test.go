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

import "testing"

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
