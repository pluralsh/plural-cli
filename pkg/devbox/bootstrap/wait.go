package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

// DevboxRunners is the deployment operator's cluster-scoped DevboxRunner resource.
var DevboxRunners = schema.GroupVersionResource{Group: "deployments.plural.sh", Version: "v1alpha1", Resource: "devboxrunners"}

// SandboxConfigs is Agent Substrate's cluster-scoped SandboxConfig resource.
var SandboxConfigs = schema.GroupVersionResource{Group: "ate.dev", Version: "v1", Resource: "sandboxconfigs"}

// SandboxCleanup says which SandboxConfigs RemoveSandboxConfigs removes and what it waits for.
type SandboxCleanup struct {
	// Runners are the device's runners, whose DevboxRunners must go first: their devboxes use the configs.
	Runners []string
	// Owner is the ID of the device's Agent Substrate service. The deployment agent marks what it applies with it
	// (OwningInventoryAnnotation). Empty when Console has none.
	Owner string
	// Verify checks the cluster is still the device's, before each round of deletes.
	Verify func(context.Context) error
}

// OwningInventoryAnnotation is how the deployment agent marks the objects of a service it applies, with the
// service's ID.
const OwningInventoryAnnotation = "config.k8s.io/owning-inventory"

// substrateDefaultConfigs are the SandboxConfigs the agent-substrate chart installs. Its bootstrap Job creates them
// too, without the agent's mark.
var substrateDefaultConfigs = []string{"gvisor-default", "microvm-default"}

// pollInterval is how often RemoveSandboxConfigs looks again.
var pollInterval = 5 * time.Second

// RemoveSandboxConfigs deletes the device's SandboxConfigs and waits for them to go, and reports whether they're
// gone within timeout. ate-controller clears their finalizer, so they must go while it still runs: the deployment
// agent deletes Agent Substrate in one pass, controller and all, and leaves them stuck otherwise.
//
// It first waits for the device's DevboxRunners, named in Runners, and any being deleted. A DevboxRunner that's
// neither, still running devboxes on configs about to go, is an error. Only the device's configs go: those marked
// with Owner, and the chart's defaults when unmarked. Others, another install's, are left alone.
func RemoveSandboxConfigs(ctx context.Context, client dynamic.Interface, cleanup SandboxCleanup, timeout time.Duration) (bool, error) {
	err := wait.PollUntilContextTimeout(ctx, pollInterval, timeout, true, func(ctx context.Context) (bool, error) {
		if cleanup.Verify != nil {
			if err := cleanup.Verify(ctx); err != nil {
				return false, err
			}
		}
		list, err := client.Resource(DevboxRunners).List(ctx, metav1.ListOptions{})
		if err != nil && !resourceGone(err) {
			return false, err
		}
		if list != nil {
			waiting := false
			for _, r := range list.Items {
				switch {
				case r.GetDeletionTimestamp() != nil || slices.Contains(cleanup.Runners, r.GetName()):
					waiting = true
				default:
					return false, fmt.Errorf("DevboxRunner %s on the cluster wasn't set up by plural devbox, and its devboxes use Agent Substrate's SandboxConfigs: "+
						"delete its service in Console first, then run down again", r.GetName())
				}
			}
			if waiting {
				return false, nil
			}
		}

		configs, err := client.Resource(SandboxConfigs).List(ctx, metav1.ListOptions{})
		if resourceGone(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		left := 0
		for _, c := range configs.Items {
			if !ownConfig(c.GetAnnotations()[OwningInventoryAnnotation], c.GetName(), cleanup.Owner) {
				continue
			}
			left++
			if c.GetDeletionTimestamp() != nil {
				continue
			}
			if err := client.Resource(SandboxConfigs).Delete(ctx, c.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return false, err
			}
		}
		return left == 0, nil
	})
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return false, nil
	}
	return err == nil, err
}

// ownConfig tells whether a SandboxConfig is the device's: marked with its Agent Substrate service, or one of the
// chart's defaults without a mark.
func ownConfig(inventory, name, owner string) bool {
	if inventory != "" {
		return owner != "" && inventory == owner
	}
	return slices.Contains(substrateDefaultConfigs, name)
}

// SubstrateServiceID returns the ID of the Agent Substrate service Console runs on cluster, or "" when there's none.
func (b *Bootstrapper) SubstrateServiceID(cluster *state.Cluster) (string, error) {
	name := SubstrateService
	svc, err := b.Console.GetClusterService(nil, &name, &cluster.Handle)
	if consoleerrors.NotFound(err) || (err == nil && svc == nil) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("looking up service %s: %w", name, err)
	}
	return svc.ID, nil
}

// resourceGone tells whether a list failed because the resource's CRD isn't installed.
func resourceGone(err error) bool {
	return apierrors.IsNotFound(err) || meta.IsNoMatchError(err)
}

// WaitNodeReady waits for the cluster's node to report Ready. With since set, its kubelet must also have renewed its
// node lease after since: a restarted cluster's stored Ready condition is the one from before it stopped.
func WaitNodeReady(ctx context.Context, client kubernetes.Interface, since time.Time, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(ctx, 3*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			// The API server may still be starting.
			return false, nil
		}
		for _, n := range nodes.Items {
			for _, c := range n.Status.Conditions {
				if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue && renewedSince(ctx, client, n.Name, since) {
					return true, nil
				}
			}
		}
		return false, nil
	})
}

func renewedSince(ctx context.Context, client kubernetes.Interface, node string, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	lease, err := client.CoordinationV1().Leases(corev1.NamespaceNodeLease).Get(ctx, node, metav1.GetOptions{})
	return err == nil && lease.Spec.RenewTime != nil && lease.Spec.RenewTime.After(since)
}

// RunnerStatus reads a DevboxRunner's Ready condition: whether it exists, is ready, and its message.
func RunnerStatus(ctx context.Context, client dynamic.Interface, name string) (exists, ready bool, message string, err error) {
	obj, err := client.Resource(DevboxRunners).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, false, "", nil
	}
	if err != nil {
		return false, false, "", err
	}
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok || cond["type"] != "Ready" {
			continue
		}
		msg, _ := cond["message"].(string)
		return true, cond["status"] == "True", msg, nil
	}
	return true, false, "", nil
}
