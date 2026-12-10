package up

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	down := func(context.Context) int { return 0 }
	certificates := func(certs []kubernetes.Certificate) func(context.Context) []kubernetes.Certificate {
		return func(context.Context) []kubernetes.Certificate { return certs }
	}
	run := func(grace, certTimeout time.Duration, ping func(context.Context) int, certs func(context.Context) []kubernetes.Certificate) error {
		observe := func(ctx context.Context, _ bool) (certificateObservation, bool) {
			return certificateObservation{startedAt: time.Now(), certs: certs(ctx)}, false
		}
		return retrier("", "", 10*time.Second, consoleAttempt("plrl-console", "console.example.com", grace, certTimeout, ping, observe))
	}

	t.Run("a successful ping never looks at certificates", func(t *testing.T) {
		err := run(time.Minute, time.Minute, func(context.Context) int { return http.StatusOK }, func(context.Context) []kubernetes.Certificate {
			t.Fatal("certificates were looked up")
			return nil
		})
		assert.NoError(t, err)
	})

	t.Run("a successful ping wins over a pending certificate", func(t *testing.T) {
		pings := 0
		up := func(context.Context) int {
			pings++
			if pings > 1 {
				return http.StatusOK
			}
			return 0
		}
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
		up := func(context.Context) int {
			pings++
			if time.Since(start) > 100*time.Millisecond {
				return http.StatusOK
			}
			return 0
		}
		assert.NoError(t, run(10*time.Millisecond, time.Minute, up, certificates(pending)))
		assert.Greater(t, pings, 1)
	})

	t.Run("the grace period restarts once the certificate is issued", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			certs := func(context.Context) []kubernetes.Certificate {
				if time.Since(start) < 100*time.Millisecond {
					return pending
				}
				return []kubernetes.Certificate{{Name: "console-tls", Ready: true}}
			}
			// There are failed probes after the original 200ms deadline. The Console
			// becomes ready before the new deadline, 200ms after issuance at 100ms.
			up := func(context.Context) int {
				if time.Since(start) >= 250*time.Millisecond {
					return http.StatusOK
				}
				return 0
			}
			require.NoError(t, run(200*time.Millisecond, time.Minute, up, certs))
		})
	})

	t.Run("verified HTTPS 503 uses the application grace period", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		status := httpStatus(t.Context(), server.Client(), server.URL)
		require.Equal(t, http.StatusServiceUnavailable, status)

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			err := run(50*time.Millisecond, time.Minute, func(context.Context) int { return status }, func(context.Context) []kubernetes.Certificate {
				t.Error("looked up an unrelated certificate despite a verified HTTPS response")
				return pending
			})
			require.ErrorContains(t, err, "HTTP 503")
			assert.Equal(t, 50*time.Millisecond, time.Since(start))
		})
	})

	t.Run("a certificate pending for too long is named", func(t *testing.T) {
		err := run(time.Minute, 20*time.Millisecond, down, certificates(pending))
		assert.EqualError(t, err, "TLS certificate for console.example.com was not issued after 0 minutes, "+inspect+
			": certificate plrl-console/console-tls is not ready: Issuing certificate as Secret does not exist")
	})

	t.Run("a failed certificate keeps the full grace period and is named", func(t *testing.T) {
		start := time.Now()
		pings := 0
		err := run(50*time.Millisecond, time.Minute, func(context.Context) int { pings++; return 0 }, certificates(failed))
		assert.EqualError(t, err, "TLS certificate for console.example.com could not be issued, "+inspect+
			": certificate plrl-console/console-tls failed to issue: order rejected")
		assert.Greater(t, pings, 1)
		assert.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)
	})

	t.Run("a successful ping wins over a failed certificate", func(t *testing.T) {
		pings := 0
		up := func(context.Context) int {
			pings++
			if pings > 3 {
				return http.StatusOK
			}
			return 0
		}
		assert.NoError(t, run(time.Minute, time.Minute, up, certificates(failed)))
	})

	t.Run("a pending certificate still extends the wait beside a failed one", func(t *testing.T) {
		start := time.Now()
		up := func(context.Context) int {
			if time.Since(start) > 100*time.Millisecond {
				return http.StatusOK
			}
			return 0
		}
		assert.NoError(t, run(10*time.Millisecond, time.Minute, up, certificates(append(failed, pending...))))
	})
}

func TestCertificateLister(t *testing.T) {
	pending := consoleCertificate(condition("Ready", "False", "DoesNotExist", "Issuing certificate as Secret does not exist"))
	client := func(dyn dynamic.Interface, calls *int) func(context.Context) (dynamic.Interface, error) {
		return func(context.Context) (dynamic.Interface, error) { *calls++; return dyn, nil }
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

	t.Run("retries a transient setup error with backoff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			lister := certificateLister(func(context.Context) (dynamic.Interface, error) {
				calls++
				if calls == 1 {
					return nil, errors.New("cluster lookup throttled")
				}
				return fakeDynamic(pending), nil
			}, "plrl-console", "console.example.com")
			require.Empty(t, lister(t.Context()))
			require.Empty(t, lister(t.Context()))
			require.Equal(t, 1, calls)
			time.Sleep(retryInterval)
			require.Len(t, lister(t.Context()), 1)
			require.Equal(t, 2, calls)
		})
	})

	t.Run("refreshes expired cluster credentials", func(t *testing.T) {
		expired := fakeDynamic()
		expired.PrependReactor("list", "certificates", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewUnauthorized("expired")
		})
		calls := 0
		lister := certificateLister(func(context.Context) (dynamic.Interface, error) {
			calls++
			if calls == 1 {
				return expired, nil
			}
			return fakeDynamic(pending), nil
		}, "plrl-console", "console.example.com")
		require.Empty(t, lister(t.Context()))
		require.Len(t, lister(t.Context()), 1)
		require.Equal(t, 2, calls)
	})

	t.Run("backs off when fresh credentials are rejected too", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rejected := fakeDynamic()
			rejected.PrependReactor("list", "certificates", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewUnauthorized("rejected")
			})
			calls := 0
			lister := certificateLister(client(rejected, &calls), "plrl-console", "console.example.com")
			// the first rejection refreshes at once, the second starts the backoff
			for i := 0; i < 4; i++ {
				require.Empty(t, lister(t.Context()))
			}
			require.Equal(t, 2, calls)
			time.Sleep(2 * retryInterval)
			require.Empty(t, lister(t.Context()))
			require.Equal(t, 3, calls)
		})
	})

	t.Run("gives up for good on an unsupported provider", func(t *testing.T) {
		calls := 0
		lister := certificateLister(func(context.Context) (dynamic.Interface, error) {
			calls++
			return nil, fmt.Errorf("%w %q", errUnsupportedProvider, "linode")
		}, "plrl-console", "console.example.com")
		require.Empty(t, lister(t.Context()))
		require.Empty(t, lister(t.Context()))
		require.Equal(t, 1, calls)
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

func TestSlowCertificateLookupDoesNotBlockHTTPS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		lookupDone := make(chan error, 1)
		list := pollCertificates(func(ctx context.Context) []kubernetes.Certificate {
			calls++
			<-ctx.Done()
			lookupDone <- ctx.Err()
			return nil
		})
		pings := 0
		ping := func(context.Context) int {
			pings++
			if pings == 3 {
				return http.StatusOK
			}
			return 0
		}
		start := time.Now()
		err := retrier("", "", certificateTimeout, consoleAttempt("plrl-console", "console.example.com",
			defaultRetryTimeout, certificateTimeout, ping, list))
		require.NoError(t, err)
		require.Equal(t, 2*retryInterval, time.Since(start))
		require.ErrorIs(t, <-lookupDone, context.Canceled)
		require.Equal(t, 1, calls)
	})
}

func TestCertificateLookupAtGraceDeadline(t *testing.T) {
	const grace = defaultRetryTimeout
	pending := []kubernetes.Certificate{{Name: "console-tls"}}
	for _, tt := range []struct {
		name        string
		delay       time.Duration
		certs       []kubernetes.Certificate
		httpsReady  time.Duration
		wantElapsed time.Duration
	}{
		{"pending result extends the wait", 15 * time.Second, pending, grace + time.Minute, grace + time.Minute},
		{"empty result ends the wait", 15 * time.Second, nil, 0, grace + retryInterval},
		{"stalled lookup keeps its original deadline", time.Hour, nil, 0, grace - retryInterval + attemptTimeout},
		{"HTTPS succeeds while lookup is stalled", time.Hour, nil, grace + retryInterval, grace + retryInterval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				release := make(chan struct{})
				defer close(release)
				list := pollCertificates(func(context.Context) []kubernetes.Certificate {
					if time.Since(start) < grace-retryInterval {
						return nil
					}
					// The lookup at 4m50s can outlive its context if a credential helper stalls.
					select {
					case <-time.After(tt.delay):
						return tt.certs
					case <-release:
						return nil
					}
				})
				ping := func(context.Context) int {
					if tt.httpsReady > 0 && time.Since(start) >= tt.httpsReady {
						return http.StatusOK
					}
					return 0
				}
				err := retrier("", "", grace+certificateTimeout,
					consoleAttempt("plrl-console", "console.example.com", grace, certificateTimeout, ping, list))
				if tt.httpsReady > 0 {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, "console failed to become ready after 5 minutes")
				}
				require.Equal(t, tt.wantElapsed, time.Since(start))
			})
		})
	}
}

func TestBYOKDeadlineDuringAuthentication(t *testing.T) {
	// client-go starts this test binary as the credential helper. Keep it blocked
	// until the parent has verified that the deployment wait returned independently.
	const helperURL = "PLURAL_TEST_BYOK_HELPER_URL"
	if url := os.Getenv(helperURL); url != "" {
		client := &http.Client{Timeout: 10 * time.Second}
		if resp, err := client.Get(url); err == nil {
			_ = resp.Body.Close()
		}
		os.Exit(1)
	}

	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
	}))
	defer server.Close()
	defer close(release)
	executable, err := os.Executable()
	require.NoError(t, err)
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
contexts:
- name: test
  context: {cluster: test, user: test}
clusters:
- name: test
  cluster: {server: "https://127.0.0.1:1"}
users:
- name: test
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1
      command: %q
      args: ["-test.run=^TestBYOKDeadlineDuringAuthentication$"]
      env: [{name: %q, value: %q}]
      interactiveMode: Never
`, executable, helperURL, server.URL)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(path, []byte(config), 0600))
	t.Setenv("KUBECONFIG", path)

	done := make(chan error, 1)
	go func() { done <- waitForConsole(time.Second) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("client-go did not start the credential helper")
	}
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(2 * time.Second):
		t.Fatal("the BYOK wait is still blocked on the credential helper")
	}
}

func TestCertificateCutoffRequiresFreshLookup(t *testing.T) {
	for _, tt := range []struct {
		name   string
		issued bool
	}{
		{"issued just before cutoff", true},
		{"still pending after cutoff", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				lookup := pollCertificates(func(ctx context.Context) []kubernetes.Certificate {
					since := time.Since(start)
					ready := tt.issued && since >= certificateTimeout-5*time.Second
					// The API has already sampled the certificate, but delivers this
					// pre-cutoff response five seconds after the cutoff.
					if since == certificateTimeout-retryInterval {
						select {
						case <-time.After(retryInterval + 5*time.Second):
						case <-ctx.Done():
							return nil
						}
					}
					return []kubernetes.Certificate{{Name: "console-tls", Ready: ready}}
				})
				ping := func(context.Context) int {
					if tt.issued && time.Since(start) >= certificateTimeout+3*retryInterval {
						return http.StatusOK
					}
					return 0
				}
				err := retrier("", "", certificateTimeout+defaultRetryTimeout,
					consoleAttempt("plrl-console", "console.example.com", defaultRetryTimeout, certificateTimeout, ping, lookup))
				if tt.issued {
					require.NoError(t, err)
					return
				}
				var terminal permanentError
				require.ErrorAs(t, err, &terminal)
				require.ErrorContains(t, err, "certificate plrl-console/console-tls is not ready")
				// The first post-cutoff lookup starts at 30m10s and is consumed at 30m20s.
				require.Equal(t, certificateTimeout+2*retryInterval, time.Since(start))
			})
		})
	}
}
