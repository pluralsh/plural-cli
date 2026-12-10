package up

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/pluralsh/plural-cli/pkg/kubernetes"
)

var certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

func shortRetryInterval(t *testing.T) {
	t.Helper()
	previous := retryInterval
	retryInterval = time.Millisecond
	t.Cleanup(func() { retryInterval = previous })
}

func consoleCertificate(conditions ...interface{}) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"spec":   map[string]interface{}{"dnsNames": []interface{}{"console.example.com"}},
		"status": map[string]interface{}{"conditions": conditions},
	}}
	u.SetAPIVersion("cert-manager.io/v1")
	u.SetKind("Certificate")
	u.SetNamespace("plrl-console")
	u.SetName("console-tls")
	return u
}

func condition(conditionType, status, reason, message string) interface{} {
	return map[string]interface{}{"type": conditionType, "status": status, "reason": reason, "message": message}
}

func fakeDynamic(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"}, objects...)
}

func TestCertificateErrors(t *testing.T) {
	tests := []struct {
		name    string
		certs   []kubernetes.Certificate
		pending string
		failed  string
	}{
		{name: "none"},
		{name: "all ready", certs: []kubernetes.Certificate{{Name: "a", Ready: true}, {Name: "b", Ready: true}}},
		{
			name:    "pending with message",
			certs:   []kubernetes.Certificate{{Name: "a", Ready: true}, {Name: "console-tls", Message: "Issuing certificate as Secret does not exist"}},
			pending: "certificate plrl-console/console-tls is not ready: Issuing certificate as Secret does not exist",
		},
		{
			name:    "pending without message",
			certs:   []kubernetes.Certificate{{Name: "console-tls"}},
			pending: "certificate plrl-console/console-tls is not ready",
		},
		{
			name:    "pending and failed are reported separately",
			certs:   []kubernetes.Certificate{{Name: "old", Failed: true, Message: "order rejected"}, {Name: "console-tls"}, {Name: "later"}},
			pending: "certificate plrl-console/console-tls is not ready",
			failed:  "certificate plrl-console/old failed to issue: order rejected",
		},
	}
	message := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pending, failed := certificateErrors("plrl-console", tt.certs)
			assert.Equal(t, tt.pending, message(pending))
			assert.Equal(t, tt.failed, message(failed))
		})
	}
}

func TestRetrier(t *testing.T) {
	shortRetryInterval(t)

	t.Run("retries until success", func(t *testing.T) {
		calls := 0
		err := retrier("", "", time.Minute, func(context.Context) error {
			if calls++; calls < 3 {
				return errors.New("not yet")
			}
			return nil
		})
		assert.NoError(t, err)
		assert.Equal(t, 3, calls)
	})

	t.Run("returns the last error on timeout", func(t *testing.T) {
		err := retrier("", "", 20*time.Millisecond, func(context.Context) error { return errors.New("not yet") })
		assert.EqualError(t, err, "not yet")
	})

	t.Run("stops at once on a permanent error", func(t *testing.T) {
		calls := 0
		start := time.Now()
		err := retrier("", "", time.Minute, func(context.Context) error {
			calls++
			return permanentError{errors.New("broken")}
		})
		assert.EqualError(t, err, "broken")
		assert.Equal(t, 1, calls)
		assert.Less(t, time.Since(start), 10*time.Second)
	})

	t.Run("a hung first attempt ends at the timeout with an error", func(t *testing.T) {
		start := time.Now()
		err := retrier("", "", 20*time.Millisecond, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 10*time.Second)
	})

	t.Run("a hung later attempt keeps the earlier error", func(t *testing.T) {
		calls := 0
		err := retrier("", "", 20*time.Millisecond, func(ctx context.Context) error {
			if calls++; calls == 1 {
				return errors.New("not yet")
			}
			<-ctx.Done()
			return ctx.Err()
		})
		assert.EqualError(t, err, "not yet")
	})
}

func TestConsoleAttempt(t *testing.T) {
	shortRetryInterval(t)

	const inspect = "inspect it with `kubectl describe certificates -n plrl-console`"
	pending := []kubernetes.Certificate{{Name: "console-tls", Message: "Issuing certificate as Secret does not exist"}}
	failed := []kubernetes.Certificate{{Name: "console-tls", Failed: true, Message: "order rejected"}}
	down := func(context.Context) bool { return false }
	certificates := func(certs []kubernetes.Certificate) func(context.Context) []kubernetes.Certificate {
		return func(context.Context) []kubernetes.Certificate { return certs }
	}
	run := func(grace, certTimeout time.Duration, ping func(context.Context) bool, certs func(context.Context) []kubernetes.Certificate) error {
		return retrier("", "", 10*time.Second, consoleAttempt("plrl-console", "console.example.com", grace, certTimeout, ping, certs))
	}

	t.Run("a successful ping never looks at certificates", func(t *testing.T) {
		err := run(time.Minute, time.Minute, func(context.Context) bool { return true }, func(context.Context) []kubernetes.Certificate {
			t.Fatal("certificates were looked up")
			return nil
		})
		assert.NoError(t, err)
	})

	t.Run("a successful ping wins over a pending certificate", func(t *testing.T) {
		pings := 0
		up := func(context.Context) bool { pings++; return pings > 1 }
		// the first attempt fails the ping and sees a pending certificate, the second answers
		assert.NoError(t, run(time.Minute, time.Minute, up, certificates(pending)))
	})

	t.Run("without certificates it fails after the grace period", func(t *testing.T) {
		start := time.Now()
		err := run(20*time.Millisecond, time.Minute, down, certificates(nil))
		assert.EqualError(t, err, "console failed to become ready after 0 minutes, you might want to inspect the resources in the plrl-console namespace")
		assert.Less(t, time.Since(start), 5*time.Second)
	})

	t.Run("a pending certificate extends the wait past the grace period", func(t *testing.T) {
		start := time.Now()
		pings := 0
		up := func(context.Context) bool { pings++; return time.Since(start) > 100*time.Millisecond }
		assert.NoError(t, run(10*time.Millisecond, time.Minute, up, certificates(pending)))
		assert.Greater(t, pings, 1)
	})

	t.Run("the grace period restarts once the certificate is issued", func(t *testing.T) {
		start := time.Now()
		certs := func(context.Context) []kubernetes.Certificate {
			if time.Since(start) < 100*time.Millisecond {
				return pending
			}
			return []kubernetes.Certificate{{Name: "console-tls", Ready: true}}
		}
		// issued at 100ms, console up at 150ms: inside the 200ms grace only if it restarted
		up := func(context.Context) bool { return time.Since(start) > 150*time.Millisecond }
		assert.NoError(t, run(200*time.Millisecond, time.Minute, up, certs))
	})

	t.Run("a certificate pending for too long is named", func(t *testing.T) {
		err := run(time.Minute, 20*time.Millisecond, down, certificates(pending))
		assert.EqualError(t, err, "TLS certificate for console.example.com was not issued after 0 minutes, "+inspect+
			": certificate plrl-console/console-tls is not ready: Issuing certificate as Secret does not exist")
	})

	t.Run("a failed certificate keeps the full grace period and is named", func(t *testing.T) {
		start := time.Now()
		pings := 0
		err := run(50*time.Millisecond, time.Minute, func(context.Context) bool { pings++; return false }, certificates(failed))
		assert.EqualError(t, err, "TLS certificate for console.example.com could not be issued, "+inspect+
			": certificate plrl-console/console-tls failed to issue: order rejected")
		assert.Greater(t, pings, 1)
		assert.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)
	})

	t.Run("a successful ping wins over a failed certificate", func(t *testing.T) {
		pings := 0
		up := func(context.Context) bool { pings++; return pings > 3 }
		assert.NoError(t, run(time.Minute, time.Minute, up, certificates(failed)))
	})

	t.Run("a pending certificate still extends the wait beside a failed one", func(t *testing.T) {
		start := time.Now()
		up := func(context.Context) bool { return time.Since(start) > 100*time.Millisecond }
		assert.NoError(t, run(10*time.Millisecond, time.Minute, up, certificates(append(failed, pending...))))
	})
}

func TestCertificateLister(t *testing.T) {
	pending := consoleCertificate(condition("Ready", "False", "DoesNotExist", "Issuing certificate as Secret does not exist"))
	client := func(dyn dynamic.Interface, calls *int) func() (dynamic.Interface, error) {
		return func() (dynamic.Interface, error) { *calls++; return dyn, nil }
	}

	t.Run("builds the client once, on first use", func(t *testing.T) {
		calls := 0
		lister := certificateLister(client(fakeDynamic(pending), &calls), "plrl-console", "console.example.com")
		assert.Equal(t, 0, calls)
		for i := 0; i < 2; i++ {
			assert.Equal(t, []kubernetes.Certificate{{Name: "console-tls", Message: "Issuing certificate as Secret does not exist"}},
				lister(context.Background()))
		}
		assert.Equal(t, 1, calls)
	})

	t.Run("gives up for good when the client can't be built", func(t *testing.T) {
		calls := 0
		lister := certificateLister(func() (dynamic.Interface, error) { calls++; return nil, errors.New("no kubeconfig") },
			"plrl-console", "console.example.com")
		assert.Empty(t, lister(context.Background()))
		assert.Empty(t, lister(context.Background()))
		assert.Equal(t, 1, calls)
	})

	t.Run("gives up for good when client setup hangs", func(t *testing.T) {
		// atomic, as the abandoned setup runs in its own goroutine
		var calls atomic.Int32
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		lister := certificateLister(func() (dynamic.Interface, error) {
			calls.Add(1)
			<-release
			return fakeDynamic(pending), nil
		}, "plrl-console", "console.example.com")

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		start := time.Now()
		assert.Empty(t, lister(ctx))
		assert.Less(t, time.Since(start), 5*time.Second)
		assert.Empty(t, lister(context.Background()))
		assert.Equal(t, int32(1), calls.Load())
	})

	t.Run("gives up for good when cert-manager isn't installed", func(t *testing.T) {
		dyn, calls, lists := fakeDynamic(pending), 0, 0
		dyn.PrependReactor("list", "certificates", func(clienttesting.Action) (bool, runtime.Object, error) {
			lists++
			return true, nil, apierrors.NewNotFound(certificateGVR.GroupResource(), "")
		})
		lister := certificateLister(client(dyn, &calls), "plrl-console", "console.example.com")
		assert.Empty(t, lister(context.Background()))
		assert.Empty(t, lister(context.Background()))
		assert.Equal(t, 1, lists)
	})

	t.Run("keeps trying after a transient error", func(t *testing.T) {
		dyn, calls, lists := fakeDynamic(pending), 0, 0
		dyn.PrependReactor("list", "certificates", func(clienttesting.Action) (bool, runtime.Object, error) {
			if lists++; lists == 1 {
				return true, nil, errors.New("connection refused")
			}
			return false, nil, nil
		})
		lister := certificateLister(client(dyn, &calls), "plrl-console", "console.example.com")
		assert.Empty(t, lister(context.Background()))
		assert.Len(t, lister(context.Background()), 1)
	})
}
