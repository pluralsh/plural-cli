package bootstrap

import (
	"bytes"
	"context"
	"testing"

	gqlclientv2 "github.com/gqlgo/gqlgenc/clientv2"
	consoleclient "github.com/pluralsh/console/go/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/pluralsh/plural-cli/pkg/test/mocks"
)

func runnerObject(conditions ...map[string]any) *unstructured.Unstructured {
	conds := make([]any, 0, len(conditions))
	for _, c := range conditions {
		conds = append(conds, c)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "deployments.plural.sh/v1alpha1",
		"kind":       "DevboxRunner",
		"metadata":   map[string]any{"name": "default"},
		"status":     map[string]any{"conditions": conds},
	}}
}

func TestProgressSnapshot(t *testing.T) {
	console := mocks.NewConsoleClient(t)
	handle := "devbox-aorus-6bdbd9"
	substrate, runner := SubstrateService, "devbox-runner-default"
	console.On("GetClusterService", (*string)(nil), &substrate, &handle).
		Return(&consoleclient.ServiceDeploymentExtended{Status: consoleclient.ServiceDeploymentStatusStale}, nil)
	console.On("GetClusterService", (*string)(nil), &runner, &handle).
		Return(nil, &gqlclientv2.ErrorResponse{GqlErrors: &gqlerror.List{{Message: "could not find resource"}}})

	stuck := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "atelet-48ps2", Namespace: SubstrateNamespace},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "objectstore-plugin", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
				Reason: "CreateContainerError", Message: `path "/var/lib/ate" is mounted on "/" but it is not a shared or slave mount`,
			}}}},
		},
	}
	running := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "rustfs-1", Namespace: SubstrateNamespace},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
	done := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "bucket-init", Namespace: SubstrateNamespace}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{DevboxRunners: "DevboxRunnerList"},
		runnerObject(
			map[string]any{"type": "Ready", "status": "False", "message": "no template revision is ready yet"},
			map[string]any{"type": "WorkerPoolReady", "status": "True"},
			map[string]any{"type": "TemplateReady", "status": "False", "message": "revision 1 is building"},
			map[string]any{"type": "ImageOutdated", "status": "False"},
		))

	p := &Progress{Console: console, Kube: fake.NewClientset(stuck, running, done), Dynamic: dyn, Cluster: handle, Runners: []string{"default"}}
	ready, lines := p.Snapshot(context.Background())
	assert.False(t, ready)
	assert.Equal(t, "stale", lines["Console service agent-substrate"])
	assert.Equal(t, "not created yet", lines["Console service devbox-runner-default"])
	assert.Equal(t, "1/2 ready", lines["Agent Substrate pods"])
	assert.Contains(t, lines["  pod atelet-48ps2"], "CreateContainerError (objectstore-plugin): path")
	assert.Equal(t, "not ready: no template revision is ready yet", lines["runner default"])
	assert.Equal(t, "revision 1 is building", lines["  runner default TemplateReady"])
	assert.NotContains(t, lines, "  runner default WorkerPoolReady")
	assert.NotContains(t, lines, "  runner default ImageOutdated")
}

func TestProgressReportsOnlyChanges(t *testing.T) {
	var out bytes.Buffer
	p := &Progress{Out: &out, seen: map[string]string{}}
	p.report(map[string]string{"Agent Substrate pods": "1/2 ready", "  pod atelet": "CreateContainerError"})
	first := out.String()
	assert.Contains(t, first, "Agent Substrate pods: 1/2 ready")
	assert.Contains(t, first, "pod atelet: CreateContainerError")

	out.Reset()
	p.report(map[string]string{"Agent Substrate pods": "1/2 ready", "  pod atelet": "CreateContainerError"})
	assert.Empty(t, out.String())

	p.report(map[string]string{"Agent Substrate pods": "2/2 ready"})
	assert.Contains(t, out.String(), "Agent Substrate pods: 2/2 ready")
	assert.Contains(t, out.String(), "pod atelet: resolved")
}

func TestPodProblem(t *testing.T) {
	unschedulable := &corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Message: "0/1 nodes are available: 1 Insufficient memory.",
	}}}}
	assert.Equal(t, "unschedulable: 0/1 nodes are available: 1 Insufficient memory.", podProblem(unschedulable))

	starting := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: "x", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
	}}}}
	assert.Empty(t, podProblem(starting))

	crashing := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: "api", RestartCount: 3, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
	}}}}
	require.Equal(t, "CrashLoopBackOff (api)", podProblem(crashing))
}
