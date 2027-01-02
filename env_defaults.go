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

// The variables an app declares with a default, NAME=?value in .env.dist
// (spec/19-import.md). Ported from upstream trustant/trustant#384.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/trustant/trustant/internal/apprepo"
	"github.com/trustant/trustant/internal/envsafe"
	"github.com/trustant/trustant/internal/settings"
)

// envDefaults are the defaults among the declarations of an app, by name. The
// variables the server supplies itself are not the app's to declare.
func envDefaults(bindings []EnvBinding) map[string]string {
	defaults := make(map[string]string)
	for _, b := range bindings {
		if b.HasDefault && !isEnvDistFixedKey(b.Name) && !isServiceRuntimeEnvKey(b.Name) {
			defaults[b.Name] = b.Default
		}
	}
	return defaults
}

// initEnvDefaults stores the default of every variable without a development
// value as that value. A value already there stays, also when the default changes.
func initEnvDefaults(app string) error {
	defaults := envDefaults(readAppEnvDistBindings(app))
	if len(defaults) == 0 {
		return nil
	}
	return updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		appCfg := wsCfg.ensureApp(app)
		changed := false
		for name, value := range defaults {
			if envsafe.CheckEnvName(name) != nil || envsafe.CheckEnvField("default", value) != nil ||
				strings.TrimSpace(value) == "" || strings.TrimSpace(appCfg.Development[name]) != "" {
				continue
			}
			if appCfg.Development == nil {
				appCfg.Development = make(map[string]string)
			}
			appCfg.Development[name] = value
			changed = true
		}
		if !changed {
			return errWorkspaceConfigUnchanged
		}
		return nil
	})
}

// envDefaultsEditable: .env.dist is written in the checkout, which an app that
// was never launched does not have.
func envDefaultsEditable(app string) bool {
	if !apprepo.IsSafePathSegment(app) {
		return false
	}
	_, err := os.Stat(filepath.Join(settings.WorkbenchDir, app))
	return err == nil
}

// envDefaultChanges is what the rows of the env editor change in the defaults of
// .env.dist: a new value, or nil for a default to remove. A row that is gone
// takes its default with it.
func envDefaultChanges(vars []EnvVar, old map[string]string, imports map[string]bool) (map[string]*string, error) {
	changes := make(map[string]*string)
	posted := make(map[string]bool)
	for _, v := range vars {
		posted[v.Name] = true
		if v.DefaultValue == nil || strings.TrimSpace(v.Name) == "" || isEnvDistFixedKey(v.Name) || isServiceRuntimeEnvKey(v.Name) {
			continue
		}
		value := strings.TrimSpace(*v.DefaultValue)
		was, had := old[v.Name]
		if had && strings.TrimSpace(was) == value {
			continue
		}
		if value == "" {
			if had {
				changes[v.Name] = nil
			}
			continue
		}
		if err := envsafe.CheckEnvName(v.Name); err != nil {
			return nil, err
		}
		if imports[v.Name] {
			return nil, fmt.Errorf("%q is imported from a shared variable: it cannot have a default", v.Name)
		}
		if err := envsafe.CheckEnvField("the default of "+v.Name, value); err != nil {
			return nil, err
		}
		if _, isRef := importRefTarget(value); isRef {
			return nil, fmt.Errorf("the default of %q cannot refer to a shared variable: declare it in the Import tab instead", v.Name)
		}
		changes[v.Name] = &value
	}
	for name := range old {
		if !posted[name] {
			changes[name] = nil
		}
	}
	return changes, nil
}

// setEnvDistDefaults changes the given defaults in .env.dist (nil removes the
// variable) and commits it. Every other line, comments included, stays as it is.
func setEnvDistDefaults(app string, changes map[string]*string) error {
	if len(changes) == 0 {
		return nil
	}
	if !envDefaultsEditable(app) {
		return fmt.Errorf("application %s has no workbench — launch it once before changing a default", app)
	}
	workbenchPath := filepath.Join(settings.WorkbenchDir, app)
	path := filepath.Join(workbenchPath, ".env.dist")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	var lines []string
	written := make(map[string]bool)
	if content := strings.TrimRight(string(data), "\r\n"); content != "" {
		for _, raw := range strings.Split(content, "\n") {
			if b, ok := parseEnvDistLine(raw); ok {
				if value, change := changes[b.Name]; change {
					if value == nil || written[b.Name] {
						continue
					}
					raw = EnvBinding{Name: b.Name, HasDefault: true, Default: *value}.line()
					written[b.Name] = true
				}
			}
			lines = append(lines, raw)
		}
	}
	var added []string
	for name, value := range changes {
		if value != nil && !written[name] {
			added = append(added, EnvBinding{Name: name, HasDefault: true, Default: *value}.line())
		}
	}
	sort.Strings(added)
	lines = append(lines, added...)

	var changed bool
	if len(lines) == 0 {
		changed, err = writeEnvDistBindings(path, nil) // removes the file
	} else {
		changed, err = writeEnvDist(path, strings.Join(lines, "\n")+"\n")
	}
	if err != nil {
		return err
	}
	if changed {
		commitEnvDist(workbenchPath)
	}
	return nil
}
