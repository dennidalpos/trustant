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
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeOpsLogin installs an `ops` that runs script on `ide login`, with a
// private wskprops file, and shortens the user wait.
func fakeOpsLogin(t *testing.T, script string, wait time.Duration) (dir, calls string) {
	t.Helper()
	dir = t.TempDir()
	calls = filepath.Join(dir, "calls")
	t.Setenv("HOME", dir)
	t.Setenv("WSK_CONFIG_FILE", filepath.Join(dir, "wskprops"))
	t.Setenv("CALLS", calls)
	body := "#!/bin/sh\necho x >>\"$CALLS\"\nn=$(wc -l <\"$CALLS\")\n" + script
	if err := os.WriteFile(filepath.Join(dir, "ops"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldWait, oldRetry := loginUserWait, loginUserRetry
	loginUserWait, loginUserRetry = wait, 10*time.Millisecond
	t.Cleanup(func() { loginUserWait, loginUserRetry = oldWait, oldRetry })
	return dir, calls
}

func countCalls(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// Right after a deploy the operator may still be creating the user: the login
// must wait for it, whatever exit status ops reports.
func TestOpsLoginWaitsForUser(t *testing.T) {
	for _, status := range []string{"0", "1"} {
		dir, calls := fakeOpsLogin(t, `if [ "$n" -lt 4 ]; then
  echo "error: login failed (400): no user demo found"; exit `+status+`
fi
printf 'APIHOST=http://x\nAUTH=a:b\n' >"$WSK_CONFIG_FILE"
`, time.Minute)
		waits := 0
		out, err := runOpsIDELogin(dir, "demo", func(bool) { waits++ })
		if err != nil {
			t.Fatalf("exit %s: %v %s", status, err, out)
		}
		if got := countCalls(t, calls); got != 4 || waits != 3 {
			t.Errorf("exit %s: calls=%d waits=%d, want 4 and 3", status, got, waits)
		}
	}
}

func TestOpsLoginUserNeverReady(t *testing.T) {
	dir, _ := fakeOpsLogin(t, `echo "error: login failed (400): no user demo found"; exit 1`+"\n", 50*time.Millisecond)
	out, err := runOpsIDELogin(dir, "demo", nil)
	if err == nil || !opsUserNotReady(out, "demo") {
		t.Fatalf("err=%v output=%s", err, out)
	}
}

// Any other failure keeps failing at once.
func TestOpsLoginDoesNotWaitOnOtherFailures(t *testing.T) {
	for script, want := range map[string]int{
		`echo "error: login failed (401): bad password"; exit 1` + "\n":        1,
		`echo "error: login failed (400): no user other found"; exit 1` + "\n": 1,
		`exit 0` + "\n": 2,
	} {
		dir, calls := fakeOpsLogin(t, script, time.Minute)
		if _, err := runOpsIDELogin(dir, "demo", func(bool) { t.Error("waited") }); err == nil {
			t.Errorf("%q: no error", script)
		}
		if got := countCalls(t, calls); got != want {
			t.Errorf("%q: calls=%d, want %d", script, got, want)
		}
	}
}

// Right after a deploy the login action may outlive the controller's blocking
// wait and answer 202 "Response not yet ready" (#260): the login must retry,
// and tell the caller the wait is the cluster's, not the account's.
func TestOpsLoginRetriesWhenTheLoginActionIsPending(t *testing.T) {
	dir, calls := fakeOpsLogin(t, `if [ "$n" -lt 3 ]; then
  echo 'error: login failed (202): {'
  echo '  "error": "Response not yet ready."'
  echo '}'; exit 0
fi
printf 'APIHOST=http://x\nAUTH=a:b\n' >"$WSK_CONFIG_FILE"
`, time.Minute)
	var pending []bool
	out, err := runOpsIDELogin(dir, "demo", func(p bool) { pending = append(pending, p) })
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := countCalls(t, calls); got != 3 || len(pending) != 2 || !pending[0] || !pending[1] {
		t.Errorf("calls=%d pending=%v, want 3 calls and two pending waits", got, pending)
	}
}

func TestOpsLoginPendingWithoutWaiterFailsAtOnce(t *testing.T) {
	dir, calls := fakeOpsLogin(t, `echo 'error: login failed (202): "Response not yet ready."'; exit 0`+"\n", time.Minute)
	out, err := runOpsIDELogin(dir, "demo", nil)
	if err == nil || !opsLoginPending(out) || countCalls(t, calls) != 1 {
		t.Fatalf("err=%v calls=%d output=%s", err, countCalls(t, calls), out)
	}
}
