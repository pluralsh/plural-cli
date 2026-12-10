package up

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/likexian/doh"
	"github.com/likexian/doh/dns"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	"github.com/pluralsh/plural-cli/pkg/kubernetes"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

const (
	defaultRetryTimeout = 5 * time.Minute
	certificateTimeout  = 30 * time.Minute
	// attemptTimeout bounds a single request, so one hung call can't use up the whole wait
	attemptTimeout = 30 * time.Second
	// clientSetupTimeout bounds pointing the kubeconfig at the cluster, which normally takes seconds
	clientSetupTimeout = time.Minute
)

// retryInterval is a variable so tests can shorten it.
var retryInterval = 10 * time.Second

// permanentError makes retrier give up at once instead of retrying until its timeout.
type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

func testDns(domain string) error {
	ping := fmt.Sprintf("Querying %s...\n", domain)
	return retrier(ping, "DNS fully resolved, testing if console is functional...\n", defaultRetryTimeout, func(ctx context.Context) error {
		return doTestDns(ctx, domain)
	})
}

func doTestDns(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	callDns := func(t dns.Type) error {
		c := doh.Use(doh.CloudflareProvider, doh.GoogleProvider)
		rsp, err := c.Query(ctx, dns.Domain(domain), t)
		if err != nil {
			return err
		}

		// close the client
		c.Close()

		// doh dns answer
		answer := rsp.Answer
		if len(answer) > 0 {
			return nil
		}

		return fmt.Errorf("dns answer was empty")
	}

	if err := callDns(dns.TypeA); err == nil {
		return nil
	}

	if err := callDns(dns.TypeCNAME); err == nil {
		return nil
	}

	if err := callDns(dns.TypeAAAA); err == nil {
		return nil
	}

	return fmt.Errorf("could not resolve %s dns domain, you likely need to wait for this to propagate", domain)
}

// pingConsole waits for the console at host to answer over HTTPS. Only the ping decides
// success, so a Certificate that isn't the one serving traffic can never fail the run.
//
// cert-manager's Certificate is consulted only after a failed ping, to explain it. ACME issuance
// can take far longer than the ping's usual allowance (~15 minutes has been seen), so while the
// certificate is still being issued the wait is extended. A failed issuance doesn't change the
// timing, only the error, so this never fails sooner than the plain ping would.
func (c *Context) pingConsole(namespace, host string) error {
	url := fmt.Sprintf("https://%s", host)
	attempt := consoleAttempt(namespace, host, defaultRetryTimeout, certificateTimeout,
		func(ctx context.Context) bool { return httpOK(ctx, url) },
		certificateLister(c.clusterClient, namespace, host))

	return retrier(fmt.Sprintf("Pinging %s...\n", url), "Found status code 200, console up!\n",
		certificateTimeout+defaultRetryTimeout, attempt)
}

func httpOK(ctx context.Context, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// consoleAttempt builds one retrier attempt. The console gets grace to answer, counted from the
// last time its certificate was seen pending, as the ingress needs a moment to pick up a newly
// issued one. A pending certificate extends the wait up to certTimeout.
func consoleAttempt(namespace, host string, grace, certTimeout time.Duration,
	ping func(context.Context) bool, certificates func(context.Context) []kubernetes.Certificate) func(context.Context) error {
	start := time.Now()
	graceStart := start
	inspect := fmt.Sprintf("inspect it with `kubectl describe certificates -n %s`", namespace)
	consoleErr := fmt.Errorf("console failed to become ready after %d minutes, you might want to inspect the resources in the %s namespace",
		int(grace.Minutes()), namespace)

	return func(ctx context.Context) error {
		if ping(ctx) {
			return nil
		}

		pending, failed := certificateErrors(namespace, certificates(ctx))
		switch {
		case pending != nil && time.Since(start) > certTimeout:
			return permanentError{fmt.Errorf("TLS certificate for %s was not issued after %d minutes, %s: %w",
				host, int(certTimeout.Minutes()), inspect, pending)}
		case pending != nil:
			graceStart = time.Now()
			fmt.Printf("The TLS certificate for %s is still being issued, waiting for it...\n", host)
			return pending
		}

		// A failed certificate changes the error but not the timing: it may not be the one
		// serving traffic, so the console still gets its full grace to answer.
		err := consoleErr
		if failed != nil {
			err = fmt.Errorf("TLS certificate for %s could not be issued, %s: %w", host, inspect, failed)
		}
		if time.Since(graceStart) > grace {
			return permanentError{err}
		}
		return err
	}
}

// clusterClient points the local kubeconfig at the cluster and returns a client for it.
// Terraform talks to the cluster with its own credentials, so until this runs the current
// kube context may be a different cluster.
func (c *Context) clusterClient() (dynamic.Interface, error) {
	if err := c.Provider.KubeConfig(); err != nil {
		return nil, err
	}

	conf, err := kubernetes.KubeConfig()
	if err != nil {
		return nil, err
	}

	return dynamic.NewForConfig(conf)
}

// boundedClient gives client setup a deadline. Providers shell out to their cloud CLI to write
// the kubeconfig, with no way to cancel it, and the retrier can't check its own deadline while
// an attempt is blocked. On timeout the setup is abandoned in the background.
func boundedClient(ctx context.Context, client func() (dynamic.Interface, error)) (dynamic.Interface, error) {
	ctx, cancel := context.WithTimeout(ctx, clientSetupTimeout)
	defer cancel()

	type result struct {
		dyn dynamic.Interface
		err error
	}
	// buffered so the abandoned setup can still finish and exit
	done := make(chan result, 1)
	go func() {
		dyn, err := client()
		done <- result{dyn, err}
	}()

	select {
	case res := <-done:
		return res.dyn, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("setting up cluster access took too long: %w", ctx.Err())
	}
}

// certificateLister returns a best-effort lookup of the Certificates covering host. It builds
// the client on first use, so nothing touches the kubeconfig when the console answers straight
// away. Any failure yields no certificates, leaving the decision to the ping.
func certificateLister(client func() (dynamic.Interface, error), namespace, host string) func(context.Context) []kubernetes.Certificate {
	var dyn dynamic.Interface
	disabled, warned := false, false
	warn := func(err error) {
		if !warned {
			utils.Warn("Could not check the TLS certificate for %s: %s\n", host, err)
			warned = true
		}
	}

	return func(ctx context.Context) []kubernetes.Certificate {
		if disabled {
			return nil
		}

		if dyn == nil {
			var err error
			if dyn, err = boundedClient(ctx, client); err != nil {
				warn(err)
				disabled = true
				return nil
			}
		}

		ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
		defer cancel()

		certs, err := kubernetes.CertificatesForHost(ctx, dyn, namespace, host)
		switch {
		case err == nil:
			return certs
		case apierrors.IsNotFound(err) || meta.IsNoMatchError(err):
			// cert-manager isn't installed, which is a supported setup and not worth a warning
			disabled = true
		default:
			// likely transient, so keep trying on later attempts
			warn(err)
		}
		return nil
	}
}

// certificateErrors describes the first certificate still being issued and the first whose
// issuance failed. Both are nil when every certificate is ready.
func certificateErrors(namespace string, certs []kubernetes.Certificate) (pending, failed error) {
	for _, cert := range certs {
		if cert.Ready {
			continue
		}

		state := "is not ready"
		if cert.Failed {
			state = "failed to issue"
		}
		err := fmt.Errorf("certificate %s/%s %s", namespace, cert.Name, state)
		if cert.Message != "" {
			err = fmt.Errorf("%w: %s", err, cert.Message)
		}

		switch {
		case cert.Failed && failed == nil:
			failed = err
		case !cert.Failed && pending == nil:
			pending = err
		}
	}
	return pending, failed
}

// waitForConsole polls until the console deployment in plrl-console has at least
// one ready replica. This works on local/BYOK clusters where TLS or public DNS
// is not available.
func waitForConsole() error {
	return retrier(
		"Waiting for console deployment to become ready...\n",
		"Console deployment is ready!\n",
		defaultRetryTimeout,
		func(ctx context.Context) error {
			kube, err := kubernetes.Kubernetes()
			if err != nil {
				return err
			}

			deploy, err := kube.GetClient().AppsV1().Deployments("plrl-console").
				Get(ctx, "console", metav1.GetOptions{})
			if err != nil {
				return err
			}

			if deploy.Status.ReadyReplicas > 0 {
				return nil
			}

			return fmt.Errorf("console deployment not ready yet (%d/%d replicas ready)",
				deploy.Status.ReadyReplicas, deploy.Status.Replicas)
		},
	)
}

// retrier calls f every retryInterval until it succeeds, returns a permanentError or timeout
// passes, and returns the last error f gave. f gets a context that expires at the timeout, so a
// hung call can't outlive it.
func retrier(retryMsg, successMsg string, timeout time.Duration, f func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var lastErr error
	for {
		fmt.Print(retryMsg)
		err := f(ctx)
		if err == nil {
			utils.Success("%s", successMsg)
			return nil
		}

		var permanent permanentError
		if errors.As(err, &permanent) {
			return err
		}

		// an attempt cut short by the timeout fails with a context error, which says less
		// than the attempt before it
		if lastErr == nil || ctx.Err() == nil {
			lastErr = err
		}

		select {
		case <-ctx.Done():
			return lastErr
		case <-time.After(retryInterval):
		}
	}
}
