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

// Package invokerpool fits the OpenWhisk invoker pool to the memory of the node
// (spec/0-preflight.md).
package invokerpool

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The server fits the OpenWhisk invoker pool to the node when it starts (#261),
// with the same rules as fit_invoker_pool in run.sh (#260; see spec/run.md).
// run.sh covers only the development loop; an installation where Trustant runs
// as sts/trustant in the cluster, or a cluster whose whisk resource was applied
// again, keeps or gets back the slim preset's 6g pool, and on an 8 GB node the
// extra action pods then wait Pending for minutes after a deploy.

const invokerPoolAnnotation = "trustant.dev/invoker-pool-original"

// invokerPoolKubectl runs kubectl against the cluster of this installation;
// tests replace it.
var invokerPoolKubectl = func(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ops", append([]string{"util", "kubectl", "--"}, args...)...)
	return cmd.Output()
}

// invokerPoolRetry is how often and how many times the start check looks again
// for a cluster that is not up yet (the server can start before k3s or the
// operator); tests shorten it.
var invokerPoolRetry = struct {
	interval time.Duration
	attempts int
}{time.Minute, 10}

type invokerPoolPod struct {
	namespace, name, phase string
	requests               []string
}

type invokerPoolInput struct {
	current, original string
	allocatable       []string
	pods              []invokerPoolPod
	marginMiB         int
	explicit          string
}

// invokerPoolPlan is the outcome of planInvokerPool: skip is set when the pool
// must stay as it is.
type invokerPoolPlan struct {
	skip                      string
	current, want, node, used int
}

var poolMemoryPattern = regexp.MustCompile(`^([0-9]+)([mMgG])$`)

// poolMiB reads a containerPool.userMemory value, which uses the OpenWhisk
// unit letters m/g (MiB/GiB).
func poolMiB(v string) (int, bool) {
	m := poolMemoryPattern.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	if m[2] == "g" || m[2] == "G" {
		n *= 1024
	}
	return n, true
}

var quantityPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([A-Za-z]*)$`)

// quantityMiB reads a Kubernetes memory quantity in MiB: binary Ki/Mi/Gi/Ti,
// decimal k/M/G, m is milli, no unit is bytes.
func quantityMiB(v string) (float64, bool) {
	if v == "" {
		return 0, true
	}
	m := quantityPattern.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	switch m[2] {
	case "Ki":
		return n / 1024, true
	case "Mi":
		return n, true
	case "Gi":
		return n * 1024, true
	case "Ti":
		return n * 1048576, true
	case "k":
		return n * 1000 / 1048576, true
	case "M":
		return n * 1000000 / 1048576, true
	case "G":
		return n * 1000000000 / 1048576, true
	case "m":
		return n / 1000 / 1048576, true
	case "":
		return n / 1048576, true
	}
	return 0, false
}

var actionPodPattern = regexp.MustCompile(`^wsk[0-9]*-`)

// planInvokerPool sizes the pool: the single node's allocatable memory minus
// the requests of every running or pending pod that is not an action pod, minus
// the margin, rounded down to 256 MiB, at least 1024 MiB and never above the
// value the cluster had before the first change. An explicit size wins.
func planInvokerPool(in invokerPoolInput) invokerPoolPlan {
	cur, ok := poolMiB(in.current)
	if !ok {
		return invokerPoolPlan{skip: fmt.Sprintf("unreadable userMemory %q", in.current)}
	}
	plan := invokerPoolPlan{current: cur}
	if in.explicit != "" {
		n, err := strconv.Atoi(in.explicit)
		if err != nil || n < 512 {
			plan.skip = "TRUSTANT_INVOKER_POOL_MB must be a number of MiB, at least 512"
			return plan
		}
		plan.want = n / 256 * 256
		return plan
	}
	used := 0.0
	for _, p := range in.pods {
		if p.phase != "Running" && p.phase != "Pending" {
			continue
		}
		if p.namespace == "openserverless" && actionPodPattern.MatchString(p.name) {
			continue
		}
		for _, r := range p.requests {
			v, ok := quantityMiB(r)
			if !ok {
				plan.skip = "a pod memory request could not be read"
				return plan
			}
			used += v
		}
	}
	if len(in.allocatable) != 1 {
		plan.skip = "not a single node with a readable allocatable memory"
		return plan
	}
	node, ok := quantityMiB(in.allocatable[0])
	if !ok || node <= 0 {
		plan.skip = "not a single node with a readable allocatable memory"
		return plan
	}
	ceiling, ok := poolMiB(in.original)
	if !ok {
		ceiling = cur
	}
	want := int(math.Floor((node-used-float64(in.marginMiB))/256)) * 256
	if want > ceiling {
		want = ceiling
	}
	if want < 1024 {
		want = 1024
	}
	plan.want, plan.node, plan.used = want, int(node), int(used)
	return plan
}

// fitInvokerPool reads the cluster, plans the pool and patches the whisk
// resource. done is false when the cluster could not be read yet and the start
// check should look again later.
func fitInvokerPool(ctx context.Context) (message string, done bool) {
	whiskOut, err := invokerPoolKubectl(ctx, "-n", "openserverless", "get", "whisk", "-o", "json")
	if err != nil {
		return "cluster not reachable yet", false
	}
	var whisks struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Configs struct {
					Invoker struct {
						ContainerPool struct {
							UserMemory string `json:"userMemory"`
						} `json:"containerPool"`
					} `json:"invoker"`
				} `json:"configs"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(whiskOut, &whisks); err != nil {
		return "unreadable whisk resource, left as it is", true
	}
	if len(whisks.Items) == 0 {
		return "no whisk resource yet", false
	}
	whisk := whisks.Items[0]
	current := whisk.Spec.Configs.Invoker.ContainerPool.UserMemory
	original := whisk.Metadata.Annotations[invokerPoolAnnotation]

	in := invokerPoolInput{
		current:  current,
		original: original,
		explicit: strings.TrimSpace(os.Getenv("TRUSTANT_INVOKER_POOL_MB")),
	}
	in.marginMiB = 512
	if v := strings.TrimSpace(os.Getenv("TRUSTANT_INVOKER_POOL_MARGIN_MB")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			in.marginMiB = n
		}
	}
	if in.explicit == "" {
		nodesOut, err := invokerPoolKubectl(ctx, "get", "nodes", "-o", "json")
		if err != nil {
			return "nodes not readable yet", false
		}
		var nodes struct {
			Items []struct {
				Status struct {
					Allocatable map[string]string `json:"allocatable"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(nodesOut, &nodes); err != nil {
			return "unreadable node list, left as it is", true
		}
		for _, n := range nodes.Items {
			in.allocatable = append(in.allocatable, n.Status.Allocatable["memory"])
		}
		podsOut, err := invokerPoolKubectl(ctx, "get", "pods", "-A", "-o", "json")
		if err != nil {
			return "pods not readable yet", false
		}
		var pods struct {
			Items []struct {
				Metadata struct {
					Namespace string `json:"namespace"`
					Name      string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Containers []struct {
						Resources struct {
							Requests map[string]string `json:"requests"`
						} `json:"resources"`
					} `json:"containers"`
				} `json:"spec"`
				Status struct {
					Phase string `json:"phase"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(podsOut, &pods); err != nil {
			return "unreadable pod list, left as it is", true
		}
		for _, p := range pods.Items {
			pod := invokerPoolPod{namespace: p.Metadata.Namespace, name: p.Metadata.Name, phase: p.Status.Phase}
			for _, c := range p.Spec.Containers {
				pod.requests = append(pod.requests, c.Resources.Requests["memory"])
			}
			in.pods = append(in.pods, pod)
		}
	}

	plan := planInvokerPool(in)
	left := current
	if left == "" {
		left = "unknown"
	}
	if plan.skip != "" {
		return fmt.Sprintf("%s, left at %s", plan.skip, left), true
	}
	basis := fmt.Sprintf("allocatable %d MiB, other pods %d MiB", plan.node, plan.used)
	if in.explicit != "" {
		basis = "TRUSTANT_INVOKER_POOL_MB"
	}
	if plan.want == plan.current {
		return fmt.Sprintf("%dm already fits (%s)", plan.current, basis), true
	}
	patch := map[string]any{
		"spec": map[string]any{"configs": map[string]any{"invoker": map[string]any{
			"containerPool": map[string]any{"userMemory": fmt.Sprintf("%dm", plan.want)},
		}}},
	}
	if original == "" {
		patch["metadata"] = map[string]any{"annotations": map[string]string{invokerPoolAnnotation: current}}
	}
	body, _ := json.Marshal(patch)
	if _, err := invokerPoolKubectl(ctx, "-n", "openserverless", "patch", "whisk/"+whisk.Metadata.Name, "--type", "merge", "-p", string(body)); err != nil {
		return fmt.Sprintf("patch to %dm failed, left at %s", plan.want, left), true
	}
	return fmt.Sprintf("%dm -> %dm (%s); the controller restarts to apply it", plan.current, plan.want, basis), true
}

// FitAtStart runs the fit in the background so a slow or absent
// cluster never delays the server. TRUSTANT_INVOKER_POOL_FIT=0 turns it off.
func FitAtStart() {
	if os.Getenv("TRUSTANT_INVOKER_POOL_FIT") == "0" {
		return
	}
	go func() {
		for attempt := 1; ; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			message, done := fitInvokerPool(ctx)
			cancel()
			if done {
				log.Printf("invoker pool: %s", message)
				return
			}
			if attempt >= invokerPoolRetry.attempts {
				log.Printf("invoker pool: %s, left as it is", message)
				return
			}
			time.Sleep(invokerPoolRetry.interval)
		}
	}()
}
