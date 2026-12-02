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
	"net"
	"os/exec"
	"strconv"
	"strings"
)

// Vite is started by the application's own configuration, so Trustant cannot
// choose its bind address. A preview listening beyond loopback serves
// application source around the host session gate: launch reports it.
const viteExposureWarning = "The app preview (Vite, port 5173) listens on the network, so it can be reached " +
	"without going through Trustant. Set server.host to \"127.0.0.1\" in the app's vite.config and launch again."

// exposedListeners reports whether `lsof -Fn` output names a listener that is
// not bound to a loopback address.
func exposedListeners(lsofOutput string) bool {
	for _, line := range strings.Split(lsofOutput, "\n") {
		name, ok := strings.CutPrefix(strings.TrimSpace(line), "n")
		if !ok {
			continue
		}
		host, _, err := net.SplitHostPort(name)
		if err != nil {
			continue
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return true
		}
	}
	return false
}

// viteExposure returns the warning for an exposed preview port, or "". It is
// best effort: without lsof nothing is reported.
func viteExposure(port int) string {
	out, err := exec.Command("lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fn").Output()
	if err != nil || !exposedListeners(string(out)) {
		return ""
	}
	return viteExposureWarning
}
