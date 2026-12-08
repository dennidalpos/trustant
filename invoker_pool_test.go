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
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakePoolCluster answers the kubectl calls of fitInvokerPool (#261) with the
// same cluster the run.sh tests use (run_invoker_pool_test.go), so both fits
// are held to the same numbers.
type fakePoolCluster struct {
	current, original string
	allocs            []string
	pods              []invokerPoolPod
	noWhisk, down     bool
	patch             string
	calls             int
}

func (f *fakePoolCluster) kubectl(_ context.Context, args ...string) ([]byte, error) {
	f.calls++
	if f.down {
		return nil, errors.New("connection refused")
	}
	cmd := strings.Join(args, " ")
	switch {
	case cmd == "-n openserverless get whisk -o json":
		if f.noWhisk {
			return []byte(`{"items":[]}`), nil
		}
		meta := map[string]any{"name": "controller"}
		if f.original != "" {
			meta["annotations"] = map[string]string{invokerPoolAnnotation: f.original}
		}
		item := map[string]any{
			"metadata": meta,
			"spec": map[string]any{"configs": map[string]any{"invoker": map[string]any{
				"containerPool": map[string]any{"userMemory": f.current},
			}}},
		}
		return json.Marshal(map[string]any{"items": []any{item}})
	case cmd == "get nodes -o json":
		var items []any
		for _, a := range f.allocs {
			items = append(items, map[string]any{"status": map[string]any{"allocatable": map[string]string{"memory": a}}})
		}
		return json.Marshal(map[string]any{"items": items})
	case cmd == "get pods -A -o json":
		var items []any
		for _, p := range f.pods {
			var containers []any
			for _, r := range p.requests {
				req := map[string]string{}
				if r != "" {
					req["memory"] = r
				}
				containers = append(containers, map[string]any{"resources": map[string]any{"requests": req}})
			}
			items = append(items, map[string]any{
				"metadata": map[string]string{"namespace": p.namespace, "name": p.name},
				"spec":     map[string]any{"containers": containers},
				"status":   map[string]string{"phase": p.phase},
			})
		}
		return json.Marshal(map[string]any{"items": items})
	case strings.HasPrefix(cmd, "-n openserverless patch whisk/controller --type merge -p "):
		f.patch = args[len(args)-1]
		return nil, nil
	}
	return nil, errors.New("unexpected kubectl " + cmd)
}

// demoPoolPods is the Demo node of 2026-12-08 (see demoPods in
// run_invoker_pool_test.go).
var demoPoolPods = []invokerPoolPod{
	{"openserverless", "controller-0", "Running", []string{"2G"}},
	{"openserverless", "couchdb-0", "Running", []string{"256Mi"}},
	{"openserverless", "redis-0", "Running", []string{"128Mi", "64Mi"}},
	{"kube-system", "coredns-1", "Running", []string{"70Mi"}},
	{"openserverless", "openserverless-postgres-1-0", "Running", []string{"383Mi"}},
	{"openserverless", "wsk0-338-prewarm-nodejs22", "Running", []string{"256Mi"}},
	{"openserverless", "wsk0-339-prewarm-python312", "Running", []string{"256Mi"}},
	{"openserverless", "cron-init-1", "Failed", []string{"512Mi"}},
	{"openserverless", "trustant-0", "Running", []string{""}},
}

func useFakePoolCluster(t *testing.T, f *fakePoolCluster) {
	t.Helper()
	saved := invokerPoolKubectl
	invokerPoolKubectl = f.kubectl
	t.Cleanup(func() { invokerPoolKubectl = saved })
	t.Setenv("TRUSTANT_INVOKER_POOL_MB", "")
	t.Setenv("TRUSTANT_INVOKER_POOL_MARGIN_MB", "")
	t.Setenv("TRUSTANT_INVOKER_POOL_FIT", "")
}

func TestServerFitShrinksAnOverfullPool(t *testing.T) {
	f := &fakePoolCluster{current: "6g", allocs: []string{"8135220Ki"}, pods: demoPoolPods}
	useFakePoolCluster(t, f)
	msg, done := fitInvokerPool(context.Background())
	want := `{"metadata":{"annotations":{"trustant.dev/invoker-pool-original":"6g"}},"spec":{"configs":{"invoker":{"containerPool":{"userMemory":"4608m"}}}}}`
	if !done || f.patch != want {
		t.Fatalf("patch = %s\nwant    %s\nmessage: %s", f.patch, want, msg)
	}
	if !strings.Contains(msg, "6144m -> 4608m") {
		t.Errorf("message: %s", msg)
	}
}

func TestServerFitLeavesAFittedPool(t *testing.T) {
	f := &fakePoolCluster{current: "4608m", original: "6g", allocs: []string{"8135220Ki"}, pods: demoPoolPods}
	useFakePoolCluster(t, f)
	msg, done := fitInvokerPool(context.Background())
	if !done || f.patch != "" || !strings.Contains(msg, "already fits") {
		t.Fatalf("patch=%q message: %s", f.patch, msg)
	}
}

func TestServerFitGivesALargerNodeThePoolBack(t *testing.T) {
	f := &fakePoolCluster{current: "4608m", original: "6g", allocs: []string{"16Gi"}, pods: demoPoolPods}
	useFakePoolCluster(t, f)
	fitInvokerPool(context.Background())
	if want := `{"spec":{"configs":{"invoker":{"containerPool":{"userMemory":"6144m"}}}}}`; f.patch != want {
		t.Fatalf("patch = %s\nwant    %s", f.patch, want)
	}
}

func TestServerFitHonoursTheOverrides(t *testing.T) {
	f := &fakePoolCluster{current: "6g", allocs: []string{"8135220Ki"}, pods: demoPoolPods}
	useFakePoolCluster(t, f)
	t.Setenv("TRUSTANT_INVOKER_POOL_FIT", "0")
	fitInvokerPoolAtStart()
	time.Sleep(50 * time.Millisecond)
	if f.calls != 0 {
		t.Fatalf("FIT=0 must not touch the cluster: %d calls", f.calls)
	}
	t.Setenv("TRUSTANT_INVOKER_POOL_FIT", "")
	t.Setenv("TRUSTANT_INVOKER_POOL_MB", "2100")
	msg, _ := fitInvokerPool(context.Background())
	if !strings.Contains(f.patch, `"userMemory":"2048m"`) || !strings.Contains(msg, "TRUSTANT_INVOKER_POOL_MB") {
		t.Fatalf("explicit pool: patch=%q message: %s", f.patch, msg)
	}
	f.patch = ""
	t.Setenv("TRUSTANT_INVOKER_POOL_MB", "100")
	msg, done := fitInvokerPool(context.Background())
	if !done || f.patch != "" || !strings.Contains(msg, "at least 512") {
		t.Fatalf("too small explicit pool: patch=%q message: %s", f.patch, msg)
	}
}

func TestServerFitSkipsWhatItCannotRead(t *testing.T) {
	for name, f := range map[string]*fakePoolCluster{
		"two nodes":       {current: "6g", allocs: []string{"8135220Ki", "8135220Ki"}, pods: demoPoolPods},
		"odd userMemory":  {current: "6 GB", allocs: []string{"8135220Ki"}, pods: demoPoolPods},
		"odd request":     {current: "6g", allocs: []string{"8135220Ki"}, pods: []invokerPoolPod{{"openserverless", "x-0", "Running", []string{"2Xb"}}}},
		"no node reading": {current: "6g", allocs: []string{""}, pods: demoPoolPods},
	} {
		useFakePoolCluster(t, f)
		msg, done := fitInvokerPool(context.Background())
		if !done || f.patch != "" || !strings.Contains(msg, "left at") {
			t.Errorf("%s: done=%v patch=%q message: %s", name, done, f.patch, msg)
		}
	}
}

func TestServerFitNeverGoesBelowFourPods(t *testing.T) {
	f := &fakePoolCluster{current: "6g", allocs: []string{"3Gi"}, pods: demoPoolPods}
	useFakePoolCluster(t, f)
	fitInvokerPool(context.Background())
	if !strings.Contains(f.patch, `"userMemory":"1024m"`) {
		t.Fatalf("patch = %s", f.patch)
	}
}

func TestServerFitWaitsForTheCluster(t *testing.T) {
	for name, f := range map[string]*fakePoolCluster{
		"cluster down": {down: true},
		"no whisk":     {noWhisk: true},
	} {
		useFakePoolCluster(t, f)
		if msg, done := fitInvokerPool(context.Background()); done {
			t.Errorf("%s: must be retried later, got done: %s", name, msg)
		}
	}

	// The start check retries until the operator has created the resource.
	f := &fakePoolCluster{current: "6g", allocs: []string{"8135220Ki"}, pods: demoPoolPods, noWhisk: true}
	useFakePoolCluster(t, f)
	savedRetry := invokerPoolRetry
	invokerPoolRetry.interval, invokerPoolRetry.attempts = 10*time.Millisecond, 5
	t.Cleanup(func() { invokerPoolRetry = savedRetry })
	done := make(chan struct{})
	invokerPoolKubectl = func(ctx context.Context, args ...string) ([]byte, error) {
		if f.calls == 2 {
			f.noWhisk = false
		}
		out, err := f.kubectl(ctx, args...)
		if f.patch != "" {
			select {
			case <-done:
			default:
				close(done)
			}
		}
		return out, err
	}
	fitInvokerPoolAtStart()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the start check did not retry until the whisk resource appeared")
	}
}
