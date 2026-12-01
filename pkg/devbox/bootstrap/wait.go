package bootstrap

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// DevboxRunners is the deployment operator's cluster-scoped DevboxRunner resource.
var DevboxRunners = schema.GroupVersionResource{Group: "deployments.plural.sh", Version: "v1alpha1", Resource: "devboxrunners"}

// WaitNodeReady waits for the cluster's node to report Ready.
func WaitNodeReady(ctx context.Context, client kubernetes.Interface, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(ctx, 3*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			// The API server may still be starting.
			return false, nil
		}
		for _, n := range nodes.Items {
			for _, c := range n.Status.Conditions {
				if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
					return true, nil
				}
			}
		}
		return false, nil
	})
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
