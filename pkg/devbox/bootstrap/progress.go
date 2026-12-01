package bootstrap

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/pluralsh/plural-cli/pkg/console"
	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/naming"
)

// Progress follows a device until its runners are ready, reporting each layer as it changes: Console's sync of the
// substrate and runner services (where a chart that can't be pulled shows up), Agent Substrate's pods on the device
// (where a container that can't start shows up), and each runner's conditions.
type Progress struct {
	Console console.ConsoleClient
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	Cluster string
	Runners []string
	Out     io.Writer
	// Interval between checks; 10s when unset.
	Interval time.Duration

	start time.Time
	seen  map[string]string
}

// Wait reports progress until every runner is Ready, or fails after timeout.
func (p *Progress) Wait(ctx context.Context, timeout time.Duration) error {
	p.start, p.seen = time.Now(), map[string]string{}
	interval := p.Interval
	if interval == 0 {
		interval = 10 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		ready, lines := p.Snapshot(ctx)
		p.report(lines)
		if ready {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the runners aren't ready after %s; they keep converging, follow them with plural devbox status", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// Snapshot reads every layer once. It returns whether all runners are ready, and a status line per key; a key
// that's missing is fine (a resolved problem, or nothing to report).
func (p *Progress) Snapshot(ctx context.Context) (bool, map[string]string) {
	lines := map[string]string{}

	for _, svc := range append([]string{SubstrateService}, runnerServices(p.Runners)...) {
		lines["Console service "+svc] = p.service(svc)
	}

	pods, err := p.Kube.CoreV1().Pods(SubstrateNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		lines["Agent Substrate pods"] = "can't list: " + err.Error()
	} else {
		total, ready := 0, 0
		for i := range pods.Items {
			pod := &pods.Items[i]
			if pod.Status.Phase == corev1.PodSucceeded {
				continue
			}
			total++
			if podReady(pod) {
				ready++
				continue
			}
			if problem := podProblem(pod); problem != "" {
				lines["  pod "+pod.Name] = problem
			}
		}
		if total == 0 {
			lines["Agent Substrate pods"] = "none yet"
		} else {
			lines["Agent Substrate pods"] = fmt.Sprintf("%d/%d ready", ready, total)
		}
	}

	allReady := len(p.Runners) > 0
	for _, name := range p.Runners {
		ready, conditions := p.runner(ctx, name)
		allReady = allReady && ready
		for k, v := range conditions {
			lines[k] = v
		}
	}
	return allReady, lines
}

func (p *Progress) service(name string) string {
	svc, err := p.Console.GetClusterService(nil, &name, &p.Cluster)
	if consoleerrors.NotFound(err) {
		return "not created yet"
	}
	if err != nil {
		return "can't read: " + err.Error()
	}
	status := strings.ToLower(string(svc.Status))
	for _, e := range svc.Errors {
		if e != nil && e.Message != "" {
			return fmt.Sprintf("%s: %s", status, trim(e.Message))
		}
	}
	return status
}

func (p *Progress) runner(ctx context.Context, name string) (bool, map[string]string) {
	key := "runner " + name
	obj, err := p.Dynamic.Resource(DevboxRunners).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, map[string]string{key: "not on the cluster yet (Console deploys it once Agent Substrate is healthy)"}
	}
	out := map[string]string{}
	ready := false
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := cond["type"].(string)
		msg, _ := cond["message"].(string)
		if typ == "Ready" {
			ready = cond["status"] == "True"
			out[key] = map[bool]string{true: "ready", false: "not ready: " + trim(msg)}[ready]
			continue
		}
		// Only what's still in the way; ImageOutdated is the one condition that's fine False.
		if cond["status"] != "True" && typ != "ImageOutdated" && typ != "" {
			out["  "+key+" "+typ] = trim(msg)
		}
	}
	if _, ok := out[key]; !ok {
		out[key] = "waiting for the operator"
	}
	return ready, out
}

// report prints the lines that changed since the last check, and the problems that went away.
func (p *Progress) report(lines map[string]string) {
	if p.Out == nil {
		return
	}
	elapsed := time.Since(p.start).Round(time.Second)
	keys := make([]string, 0, len(lines))
	for k := range lines {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return order(keys[i]) < order(keys[j]) })
	for _, k := range keys {
		if p.seen[k] != lines[k] {
			fmt.Fprintf(p.Out, "  [%s] %s: %s\n", elapsed, strings.TrimSpace(k), lines[k])
		}
	}
	for k := range p.seen {
		if _, ok := lines[k]; !ok && strings.HasPrefix(k, "  ") {
			fmt.Fprintf(p.Out, "  [%s] %s: resolved\n", elapsed, strings.TrimSpace(k))
		}
	}
	p.seen = lines
}

// order groups the lines: Console, then pods, then runners, each detail after its summary.
func order(key string) string {
	k := strings.TrimSpace(key)
	switch {
	case strings.HasPrefix(k, "Console"):
		return "1" + k
	case strings.HasPrefix(k, "Agent Substrate"), strings.HasPrefix(k, "pod "):
		return "2" + strings.Replace(k, "Agent Substrate pods", "pod", 1)
	default:
		return "3" + k
	}
}

func runnerServices(runners []string) []string {
	out := make([]string, 0, len(runners))
	for _, r := range runners {
		out = append(out, naming.RunnerService(r))
	}
	return out
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podProblem says why a pod isn't ready, when there's more to say than "starting".
func podProblem(pod *corev1.Pod) string {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Message != "" {
			return "unschedulable: " + trim(c.Message)
		}
	}
	statuses := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, s := range statuses {
		if w := s.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" && w.Reason != "ContainerCreating" {
			if w.Message != "" {
				return fmt.Sprintf("%s (%s): %s", w.Reason, s.Name, trim(w.Message))
			}
			return fmt.Sprintf("%s (%s)", w.Reason, s.Name)
		}
		if t := s.State.Terminated; t != nil && t.ExitCode != 0 && s.RestartCount > 0 {
			return fmt.Sprintf("%s restarted %d times, last exit %d (%s)", s.Name, s.RestartCount, t.ExitCode, t.Reason)
		}
	}
	return ""
}

func trim(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > 180 {
		return msg[:177] + "..."
	}
	return msg
}
