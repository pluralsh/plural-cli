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

// pingConsole uses certificate state to extend the wait while the ingress cannot answer over HTTPS.
func (c *Context) pingConsole(namespace, host string) error {
	url := "https://" + host
	lookup := certificateLister(c.clusterClient, namespace, host)
	attempt := consoleAttempt(namespace, host, defaultRetryTimeout, certificateTimeout,
		func(ctx context.Context) int { return httpStatus(ctx, http.DefaultClient, url) }, pollCertificates(lookup))

	return retrier(fmt.Sprintf("Pinging %s...\n", url), "Found status code 200, console up!\n",
		certificateTimeout+defaultRetryTimeout, attempt)
}

// httpStatus returns zero when no HTTP response was received.
func httpStatus(ctx context.Context, client *http.Client, url string) int {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func consoleAttempt(namespace, host string, grace, certTimeout time.Duration,
	ping func(context.Context) int, certificates certificatePoll) func(context.Context) error {
	graceStart := time.Now()
	cutoff := graceStart.Add(certTimeout)
	wasPending := false
	inspect := fmt.Sprintf("inspect it with `kubectl describe certificates -n %s`", namespace)
	consoleErr := fmt.Errorf("console failed to become ready after %d minutes, you might want to inspect the resources in the %s namespace",
		int(grace.Minutes()), namespace)

	return func(ctx context.Context) error {
		status := ping(ctx)
		if status == http.StatusOK {
			return nil
		}

		err := consoleErr
		graceExpired := time.Since(graceStart) >= grace
		var waitingForLookup bool
		if status == 0 {
			// At the fallback deadline, only collect a lookup already in progress.
			var observation certificateObservation
			observation, waitingForLookup = certificates(ctx, !graceExpired || wasPending)
			pending, failed := certificateErrors(namespace, observation.certs)
			if pending != nil {
				// A lookup started before the cutoff can miss issuance even if it returns later.
				if !observation.startedAt.Before(cutoff) {
					return permanentError{fmt.Errorf("TLS certificate for %s was not issued after %d minutes, %s: %w",
						host, int(certTimeout.Minutes()), inspect, pending)}
				}
				wasPending = true
				fmt.Printf("The TLS certificate for %s is still being issued, waiting for it...\n", host)
				return pending
			}
			if failed != nil {
				err = fmt.Errorf("TLS certificate for %s could not be issued, %s: %w", host, inspect, failed)
			}
		} else {
			err = fmt.Errorf("%w (HTTP %d)", consoleErr, status)
		}

		if wasPending {
			// Give the ingress a full grace period once issuance stops blocking it.
			graceStart = time.Now()
			wasPending = false
		} else if graceExpired && !waitingForLookup {
			return permanentError{err}
		}
		return err
	}
}

type certificateObservation struct {
	startedAt time.Time
	certs     []kubernetes.Certificate
}

type certificatePoll func(ctx context.Context, startLookup bool) (last certificateObservation, waiting bool)

// pollCertificates allows one lookup at a time. HTTPS continues to be polled even while
// a cloud credential helper or the Kubernetes API is slow. The retrier cancels ctx on exit.
func pollCertificates(lookup func(context.Context) []kubernetes.Certificate) certificatePoll {
	var inFlight chan certificateObservation
	var last certificateObservation
	var deadline time.Time
	return func(ctx context.Context, startLookup bool) (certificateObservation, bool) {
		if inFlight != nil {
			select {
			case last = <-inFlight:
				inFlight = nil
			default:
				// A credential helper can ignore cancellation and outlive its request.
				return last, time.Now().Before(deadline)
			}
		}
		if !startLookup {
			return last, false
		}
		lookupCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		deadline, _ = lookupCtx.Deadline()
		inFlight = make(chan certificateObservation, 1)
		go func(result chan<- certificateObservation) {
			defer cancel()
			startedAt := time.Now()
			result <- certificateObservation{startedAt: startedAt, certs: lookup(lookupCtx)}
		}(inFlight)
		return last, true
	}
}

func certificateLister(client func(context.Context) (dynamic.Interface, error), namespace, host string) func(context.Context) []kubernetes.Certificate {
	var dyn dynamic.Interface
	disabled, warned := false, false
	var nextSetup time.Time
	delay := retryInterval
	return func(ctx context.Context) []kubernetes.Certificate {
		if disabled {
			return nil
		}
		var err error
		if dyn == nil {
			if time.Now().Before(nextSetup) {
				return nil
			}
			dyn, err = client(ctx)
			if errors.Is(err, errUnsupportedProvider) {
				disabled = true
				return nil
			}
			if err != nil {
				nextSetup = time.Now().Add(delay)
				delay = min(2*delay, time.Minute)
			}
		}
		if err == nil {
			var certs []kubernetes.Certificate
			certs, err = kubernetes.CertificatesForHost(ctx, dyn, namespace, host)
			switch {
			case err == nil:
				delay = retryInterval
				return certs
			case apierrors.IsNotFound(err) || meta.IsNoMatchError(err):
				disabled = true
				return nil
			case apierrors.IsUnauthorized(err):
				dyn = nil
				if delay == retryInterval {
					// The provider token expires during a long wait for issuance, so the
					// first rejection is routine: refresh on the next lookup, quietly.
					delay *= 2
					return nil
				}
				// A fresh token was rejected too, so back off like a failed setup.
				nextSetup = time.Now().Add(delay)
				delay = min(2*delay, time.Minute)
			}
		}
		if !warned && !errors.Is(err, context.Canceled) {
			utils.Warn("Could not check the TLS certificate for %s: %s\n", host, err)
			warned = true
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
func waitForConsole(timeout time.Duration) error {
	return retrier(
		"Waiting for console deployment to become ready...\n",
		"Console deployment is ready!\n",
		timeout,
		func(ctx context.Context) error {
			// client-go exec credential helpers can stay blocked after the request deadline.
			result := make(chan error, 1)
			go func() { result <- consoleDeploymentReady(ctx) }()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-result:
				return err
			}
		},
	)
}

func consoleDeploymentReady(ctx context.Context) error {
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
}

// retrier calls f every retryInterval until it succeeds, returns a permanentError or timeout
// passes, and returns the last error f gave. f must honor the context deadline.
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
