package up

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// roundTripper lets a test decide the outcome of each ping.
type roundTripper func(attempt int) (int, error)

func (f roundTripper) client() *http.Client {
	attempts := 0
	return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		status, err := f(attempts)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConsoleProgressUsesCommandOutput(t *testing.T) {
	var out bytes.Buffer
	SetCommandOutput(&out, &out)
	t.Cleanup(func() { SetCommandOutput(nil, nil) })
	assert.NoError(t, retrier("Checking DNS\n", "Ready\n", func(context.Context) error { return nil }))
	client := roundTripper(func(int) (int, error) { return http.StatusOK, nil }).client()
	assert.NoError(t, pingWith(client, "https://console.example.com", time.Second, time.Second, time.Millisecond))
	assert.Contains(t, out.String(), "Checking DNS")
	assert.Contains(t, out.String(), "Pinging https://console.example.com")
}

func TestPing(t *testing.T) {
	const (
		timeout     = 50 * time.Millisecond
		certTimeout = 300 * time.Millisecond
		interval    = time.Millisecond
		consoleErr  = "console failed to become ready after 0 minutes, you might want to inspect the resources in the plrl-console namespace"
	)
	certErr := &tls.CertificateVerificationError{Err: assert.AnError}
	run := func(f roundTripper) error {
		return pingWith(f.client(), "https://console.example.com", timeout, certTimeout, interval)
	}

	t.Run("returns once the console answers", func(t *testing.T) {
		assert.NoError(t, run(func(attempt int) (int, error) {
			if attempt < 3 {
				return http.StatusServiceUnavailable, nil
			}
			return http.StatusOK, nil
		}))
	})

	t.Run("fails after the timeout when the console never answers", func(t *testing.T) {
		start := time.Now()
		err := run(func(int) (int, error) { return http.StatusServiceUnavailable, nil })
		assert.EqualError(t, err, consoleErr)
		assert.Less(t, time.Since(start), certTimeout)
	})

	t.Run("a connection error doesn't extend the wait", func(t *testing.T) {
		start := time.Now()
		err := run(func(int) (int, error) { return 0, assert.AnError })
		assert.EqualError(t, err, consoleErr)
		assert.Less(t, time.Since(start), certTimeout)
	})

	t.Run("a certificate error extends the wait past the timeout", func(t *testing.T) {
		start := time.Now()
		assert.NoError(t, run(func(int) (int, error) {
			if time.Since(start) < 3*timeout {
				return 0, certErr
			}
			return http.StatusOK, nil
		}))
	})

	t.Run("the timeout starts over once the certificate is issued", func(t *testing.T) {
		start := time.Now()
		// certificate at 2x the timeout, console up 0.5x later: only inside a fresh timeout
		assert.NoError(t, run(func(int) (int, error) {
			switch elapsed := time.Since(start); {
			case elapsed < 2*timeout:
				return 0, certErr
			case elapsed < 2*timeout+timeout/2:
				return http.StatusServiceUnavailable, nil
			}
			return http.StatusOK, nil
		}))
	})

	t.Run("a certificate that is never issued is named", func(t *testing.T) {
		start := time.Now()
		err := run(func(int) (int, error) { return 0, certErr })
		assert.ErrorContains(t, err, "console's TLS certificate was not issued after 0 minutes, "+
			"inspect it with `kubectl describe certificates -n plrl-console`: tls: failed to verify certificate")
		assert.GreaterOrEqual(t, time.Since(start), certTimeout)
	})
}

// The extension depends on net/http reporting an untrusted certificate as a
// tls.CertificateVerificationError, so check that against a real TLS server.
func TestPingAgainstUntrustedCertificate(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()

	start := time.Now()
	err := pingWith(&http.Client{}, server.URL, 20*time.Millisecond, 100*time.Millisecond, time.Millisecond)
	assert.ErrorContains(t, err, "console's TLS certificate was not issued")
	assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	assert.Zero(t, requests.Load())

	assert.NoError(t, pingWith(server.Client(), server.URL, 20*time.Millisecond, 100*time.Millisecond, time.Millisecond))
}
