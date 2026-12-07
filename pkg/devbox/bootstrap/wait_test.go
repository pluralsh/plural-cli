package bootstrap

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestRemoveSandboxConfigs(t *testing.T) {
	pollInterval = 10 * time.Millisecond
	t.Cleanup(func() { pollInterval = 5 * time.Second })

	obj := func(gvr schema.GroupVersionResource, kind, name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion(gvr.GroupVersion().String())
		u.SetKind(kind)
		u.SetName(name)
		return u
	}
	runner := func(name string) *unstructured.Unstructured { return obj(DevboxRunners, "DevboxRunner", name) }
	config := func(name, inventory string) *unstructured.Unstructured {
		c := obj(SandboxConfigs, "SandboxConfig", name)
		if inventory != "" {
			c.SetAnnotations(map[string]string{OwningInventoryAnnotation: inventory})
		}
		return c
	}
	deleting := func(u *unstructured.Unstructured) *unstructured.Unstructured {
		u.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
		u.SetFinalizers([]string{"example.com/finalizer"})
		return u
	}
	client := func(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
		return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			DevboxRunners:  "DevboxRunnerList",
			SandboxConfigs: "SandboxConfigList",
		}, objects...)
	}
	configs := func(c *dynamicfake.FakeDynamicClient) []string {
		list, err := c.Resource(SandboxConfigs).List(context.Background(), metav1.ListOptions{})
		require.NoError(t, err)
		names := make([]string, 0, len(list.Items))
		for _, i := range list.Items {
			names = append(names, i.GetName())
		}
		return names
	}
	run := func(c *dynamicfake.FakeDynamicClient, cleanup SandboxCleanup) (bool, error) {
		return RemoveSandboxConfigs(context.Background(), c, cleanup, 200*time.Millisecond)
	}

	t.Run("waits for the device's runners first", func(t *testing.T) {
		c := client(runner("default"), config("gvisor-default", "svc-1"))
		done, err := run(c, SandboxCleanup{Runners: []string{"default"}, Owner: "svc-1"})
		require.NoError(t, err)
		assert.False(t, done)
		assert.Equal(t, []string{"gvisor-default"}, configs(c), "nothing is deleted while a runner's devboxes may use it")
	})

	t.Run("waits for a runner being deleted", func(t *testing.T) {
		c := client(deleting(runner("removed-earlier")), config("gvisor-default", "svc-1"))
		done, err := run(c, SandboxCleanup{Owner: "svc-1"})
		require.NoError(t, err)
		assert.False(t, done)
		assert.Len(t, configs(c), 1)
	})

	t.Run("refuses while a runner it didn't set up still runs", func(t *testing.T) {
		c := client(runner("someone-elses"), config("gvisor-default", "svc-1"))
		_, err := run(c, SandboxCleanup{Runners: []string{"default"}, Owner: "svc-1"})
		assert.ErrorContains(t, err, "DevboxRunner someone-elses on the cluster wasn't set up by plural devbox")
		assert.Len(t, configs(c), 1)
	})

	t.Run("deletes only the device's configs", func(t *testing.T) {
		c := client(
			config("gvisor-default", "svc-1"),   // applied by the device's Agent Substrate
			config("microvm-default", ""),       // created by its bootstrap Job
			config("team-gpu", "svc-other"),     // another service's
			config("hand-made", ""),             // nobody's we know
			config("gvisor-default-2", "svc-1"), // the device's, under any name
		)
		done, err := run(c, SandboxCleanup{Owner: "svc-1"})
		require.NoError(t, err)
		assert.True(t, done)
		assert.ElementsMatch(t, []string{"team-gpu", "hand-made"}, configs(c))
	})

	t.Run("waits while one is still being deleted", func(t *testing.T) {
		c := client(deleting(config("gvisor-default", "svc-1")))
		done, err := run(c, SandboxCleanup{Owner: "svc-1"})
		require.NoError(t, err)
		assert.False(t, done)
	})

	t.Run("done when Agent Substrate isn't installed", func(t *testing.T) {
		c := client()
		c.PrependReactor("list", "sandboxconfigs", func(_ k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewNotFound(SandboxConfigs.GroupResource(), "")
		})
		done, err := run(c, SandboxCleanup{})
		require.NoError(t, err)
		assert.True(t, done)
	})

	t.Run("stops when the cluster isn't the device's anymore", func(t *testing.T) {
		c := client(config("gvisor-default", "svc-1"))
		_, err := run(c, SandboxCleanup{Owner: "svc-1", Verify: func(context.Context) error { return errors.New("another cluster") }})
		assert.ErrorContains(t, err, "another cluster")
		assert.Len(t, configs(c), 1)
	})
}
