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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// poolCluster is what the fake `kube` answers for fit_invoker_pool.
type poolCluster struct {
	current, original, alloc, pods string
	env                            string
}

// runFitInvokerPool extracts fit_invoker_pool from run.sh (#260) and runs it
// against a fake `kube`; it returns the output and the merge patch sent, if any.
func runFitInvokerPool(t *testing.T, c poolCluster) (string, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	content, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(content), "\r\n", "\n")
	start := strings.Index(script, "fit_invoker_pool() {")
	if start < 0 {
		t.Fatal("run.sh lost fit_invoker_pool")
	}
	end := strings.Index(script[start:], "\n}\nfit_invoker_pool\n")
	if end < 0 {
		t.Fatal("fit_invoker_pool is not followed by its call")
	}
	block := script[start : start+end+len("\n}\n")]
	dir := t.TempDir()
	files := map[string]string{"current": c.current, "original": c.original, "alloc": c.alloc, "pods": c.pods}
	for name, value := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fake := `kube() {
  case "$*" in
    "-n openserverless get whisk -o name") echo whisk.openserverless.org/controller ;;
    *"userMemory}"*) cat current ;;
    *"invoker-pool-original}"*) cat original ;;
    "get nodes "*) cat alloc ;;
    "get pods -A "*) cat pods ;;
    *" patch "*) shift 6; echo "$2" > patch ;;
    *) echo "unexpected kube $*" >&2; return 1 ;;
  esac
}
`
	harness := c.env + "\n" + fake + block + "fit_invoker_pool\n"
	path := filepath.Join(dir, "h.sh")
	if err := os.WriteFile(path, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, path)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	patch, _ := os.ReadFile(filepath.Join(dir, "patch"))
	return string(out), strings.TrimSpace(string(patch))
}

// The Demo node of 2026-12-08: 8135220Ki allocatable, 2431 MiB requested by
// the platform's pods, three prewarm action pods that must not count.
const demoPods = `openserverless controller-0 Running 2G,
openserverless couchdb-0 Running 256Mi,
openserverless redis-0 Running 128Mi,64Mi,
kube-system coredns-1 Running 70Mi,
openserverless openserverless-postgres-1-0 Running 383Mi,
openserverless wsk0-338-prewarm-nodejs22 Running 256Mi,
openserverless wsk0-339-prewarm-python312 Running 256Mi,
openserverless cron-init-1 Failed 512Mi,
`

func TestFitInvokerPoolShrinksAnOverfullPool(t *testing.T) {
	out, patch := runFitInvokerPool(t, poolCluster{current: "6g", alloc: "8135220Ki", pods: demoPods})
	// 2G is 1907.3 MiB: others 2808.3, (7944.5 - 2808.3 - 512) / 256 = 18.06 -> 18 pods.
	want := `{"metadata":{"annotations":{"trustant.dev/invoker-pool-original":"6g"}},"spec":{"configs":{"invoker":{"containerPool":{"userMemory":"4608m"}}}}}`
	if patch != want {
		t.Fatalf("patch = %s\nwant    %s\noutput: %s", patch, want, out)
	}
	if !strings.Contains(out, "6144m -> 4608m") {
		t.Errorf("output: %s", out)
	}
}

func TestFitInvokerPoolLeavesAFittedPool(t *testing.T) {
	out, patch := runFitInvokerPool(t, poolCluster{current: "4608m", original: "6g", alloc: "8135220Ki", pods: demoPods})
	if patch != "" || !strings.Contains(out, "already fits") {
		t.Fatalf("patch=%q output: %s", patch, out)
	}
}

func TestFitInvokerPoolGivesALargerNodeThePoolBack(t *testing.T) {
	out, patch := runFitInvokerPool(t, poolCluster{current: "4608m", original: "6g", alloc: "16Gi", pods: demoPods})
	want := `{"spec":{"configs":{"invoker":{"containerPool":{"userMemory":"6144m"}}}}}`
	if patch != want {
		t.Fatalf("patch = %s\nwant    %s\noutput: %s", patch, want, out)
	}
}

func TestFitInvokerPoolHonoursTheOverrides(t *testing.T) {
	out, patch := runFitInvokerPool(t, poolCluster{current: "6g", alloc: "8135220Ki", pods: demoPods, env: "TRUSTANT_INVOKER_POOL_FIT=0"})
	if patch != "" || out != "" {
		t.Fatalf("FIT=0 must do nothing: patch=%q output=%q", patch, out)
	}
	out, patch = runFitInvokerPool(t, poolCluster{current: "6g", alloc: "8135220Ki", pods: demoPods, env: "TRUSTANT_INVOKER_POOL_MB=2100"})
	if !strings.Contains(patch, `"userMemory":"2048m"`) || !strings.Contains(out, "TRUSTANT_INVOKER_POOL_MB") {
		t.Fatalf("explicit pool: patch=%q output=%s", patch, out)
	}
}

func TestFitInvokerPoolSkipsWhatItCannotRead(t *testing.T) {
	for name, c := range map[string]poolCluster{
		"two nodes":       {current: "6g", alloc: "8135220Ki 8135220Ki", pods: demoPods},
		"odd userMemory":  {current: "6 GB", alloc: "8135220Ki", pods: demoPods},
		"odd request":     {current: "6g", alloc: "8135220Ki", pods: "openserverless x-0 Running 2Xb,\n"},
		"no node reading": {current: "6g", alloc: "", pods: demoPods},
	} {
		out, patch := runFitInvokerPool(t, c)
		if patch != "" || !strings.Contains(out, "left at") {
			t.Errorf("%s: patch=%q output=%s", name, patch, out)
		}
	}
}

func TestFitInvokerPoolNeverGoesBelowFourPods(t *testing.T) {
	_, patch := runFitInvokerPool(t, poolCluster{current: "6g", alloc: "3Gi", pods: demoPods})
	if !strings.Contains(patch, `"userMemory":"1024m"`) {
		t.Fatalf("patch = %s", patch)
	}
}
