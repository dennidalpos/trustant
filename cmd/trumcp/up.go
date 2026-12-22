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
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// --up is what start.sh and start.ps1 run in the background next to run.sh. It
// waits for Trustant, checks that the MCP server lists its tools and registers
// trumcp in the agents given (spec/22-mcpserver.md).

// Test seams.
var (
	upServerWait = 10 * time.Minute // for Trustant to listen: the first start builds it
	upPoll       = time.Second
	upQuiet      = 90 * time.Second // then say what it is waiting for
	upFlap       = 30 * time.Second // connection errors tolerated once Trustant answered
)

// coreTools must be listed by a working MCP server.
var coreTools = []string{"apps_list", "app_select", "app_status", "app_save", "files_list", "files_read", "files_write", "action_invoke"}

type upAgent struct {
	name string
	pick func(*options)
}

// agents are the ones asked for; with --all, those of them that are installed.
func (o options) agents() []upAgent {
	var a []upAgent
	desktopPaths, _ := desktopConfigs()
	for _, c := range []struct {
		wanted  bool
		configs []string
		upAgent
	}{
		{o.claude, []string{claudeCodeConfig()}, upAgent{"Claude Code", func(o *options) { o.claude = true }}},
		{o.desktop, desktopPaths, upAgent{"Claude Desktop", func(o *options) { o.desktop = true }}},
		{o.code, []string{codexConfig()}, upAgent{"Codex", func(o *options) { o.code = true }}},
	} {
		if c.wanted && (!o.all || installed(c.configs)) {
			a = append(a, c.upAgent)
		}
	}
	return a
}

// up returns the process exit code. reg registers one agent (registerAs).
func up(ctx context.Context, o options, v *vm, out io.Writer, reg func(options) error) int {
	// \r\n: on macOS the terminal is in raw mode while `limactl shell` runs.
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\r\n", a...) }
	agents := o.agents()
	if o.all && len(agents) == 0 {
		say("- MCP server not registered: no Claude Code, Claude Desktop or Codex found")
		return 0
	}
	tools, err := upCheck(ctx, v, say)
	if ctx.Err() != nil {
		return 130
	}
	if err != nil {
		say("✗ MCP server not registered: %v", err)
		return 1
	}

	quiet = true
	var names []string
	for _, a := range agents {
		one := options{port: o.port}
		a.pick(&one)
		err := reg(one)
		if err == nil {
			names = append(names, a.name)
			continue
		}
		say("⚠ %s", strings.ReplaceAll(err.Error(), "\n", "\r\n⚠ "))
		var p partial
		if errors.As(err, &p) {
			names = append(names, a.name+" (not in every config file)")
		}
	}
	if len(names) == 0 {
		say("✗ MCP server ready (%d tools), but registered in no agent", tools)
		return 1
	}
	say("✓ MCP server ready (%d tools), registered as %s in %s", tools, serverName, strings.Join(names, ", "))
	say("  Open a new session of the agent and ask it to list the Trustant apps")
	return 0
}

// upCheck waits for Trustant and returns how many tools its MCP server has.
func upCheck(ctx context.Context, v *vm, say func(string, ...any)) (int, error) {
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	start, told := time.Now(), false
	for {
		err := v.check(ctx)
		if err == nil {
			break
		}
		if !told && time.Since(start) > upQuiet {
			told = true
			say("Waiting for Trustant on port %d before registering the MCP server...", v.port)
		}
		if time.Since(start) > upServerWait || !sleep(upPoll) {
			return 0, err
		}
	}
	// Air can restart Trustant just after it answered.
	for start := time.Now(); ; {
		tools, err := upTools(ctx, v)
		var f flap
		if err == nil || !errors.As(err, &f) || time.Since(start) > upFlap || !sleep(upPoll) {
			return tools, err
		}
	}
}

// flap marks a transport error, worth another try.
type flap struct{ error }

func (f flap) Unwrap() error { return f.error }

func upTools(ctx context.Context, v *vm) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	s, err := mcp.NewClient(&mcp.Implementation{Name: "trumcp", Version: "1.0.0"}, &mcp.ClientOptions{Logger: quietLogger()}).
		Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   v.base() + "/mcp",
			HTTPClient: &http.Client{Transport: authTransport{v}},
		}, nil)
	if err != nil {
		return 0, flap{fmt.Errorf("cannot connect to %s/mcp: %w", v.base(), err)}
	}
	defer s.Close()
	have := map[string]bool{}
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return 0, flap{fmt.Errorf("listing the tools: %w", err)}
		}
		have[t.Name] = true
	}
	var missing []string
	for _, name := range coreTools {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return 0, fmt.Errorf("tools missing: %s", strings.Join(missing, ", "))
	}
	return len(have), nil
}
