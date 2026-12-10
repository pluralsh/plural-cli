package up

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/likexian/doh"
	"github.com/likexian/doh/dns"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pluralsh/plural-cli/pkg/kubernetes"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

func testDns(domain string) error {
	ping := fmt.Sprintf("Querying %s...\n", domain)
	return retrier(ping, "DNS fully resolved, testing if console is functional...\n", func() error {
		return doTestDns(domain)
	})
}

func doTestDns(domain string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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

const (
	pingTimeout  = 5 * time.Minute
	pingInterval = 10 * time.Second
	// certificateTimeout is how long ping keeps going while the console has no valid certificate.
	// ACME issuance has been seen to take ~15 minutes.
	certificateTimeout = 30 * time.Minute
)

func ping(url string) error {
	return pingWith(http.DefaultClient, url, pingTimeout, certificateTimeout, pingInterval)
}

// pingWith gives the console timeout to answer with a 200. Until cert-manager has issued the
// console's certificate the ingress serves a default one, which fails verification, so while
// that is the failure the wait is extended up to certTimeout, and timeout starts over once the
// certificate is in place.
func pingWith(client *http.Client, url string, timeout, certTimeout, interval time.Duration) error {
	start := time.Now()
	deadline := start.Add(timeout)
	waitingForCert := false
	for {
		fmt.Printf("Pinging %s...\n", url)
		err := get(client, url)
		if err == nil {
			utils.Success("Found status code 200, console up!\n")
			return nil
		}

		var certErr *tls.CertificateVerificationError
		switch {
		case !errors.As(err, &certErr):
			if time.Now().After(deadline) {
				return fmt.Errorf("console failed to become ready after %d minutes, you might want to inspect the resources in the plrl-console namespace",
					int(timeout.Minutes()))
			}
		case time.Since(start) >= certTimeout:
			return fmt.Errorf("console's TLS certificate was not issued after %d minutes, inspect it with `kubectl describe certificates -n plrl-console`: %w",
				int(certTimeout.Minutes()), certErr)
		default:
			if !waitingForCert {
				utils.Highlight("Console's TLS certificate isn't issued yet, this can take a while...\n")
				waitingForCert = true
			}
			deadline = time.Now().Add(timeout)
		}

		time.Sleep(interval)
	}
}

func get(client *http.Client, url string) error {
	// one hung request must not outlast the wait
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}
	return nil
}

// waitForConsole polls until the console deployment in plrl-console has at least
// one ready replica. This works on local/BYOK clusters where TLS or public DNS
// is not available.
func waitForConsole() error {
	return retrier(
		"Waiting for console deployment to become ready...\n",
		"Console deployment is ready!\n",
		func() error {
			kube, err := kubernetes.Kubernetes()
			if err != nil {
				return err
			}

			deploy, err := kube.GetClient().AppsV1().Deployments("plrl-console").
				Get(context.Background(), "console", metav1.GetOptions{})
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

func retrier(retryMsg, successMsg string, f func() error) error {
	done := make(chan bool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	var resErr error
	defer cancel()

	go func() {
		for {
			fmt.Print(retryMsg)
			err := f()
			if err == nil {
				utils.Success("%s", successMsg)
				done <- true
				return
			}
			resErr = err
			time.Sleep(10 * time.Second)
		}
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return resErr
	}
}
