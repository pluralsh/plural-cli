package kubernetes

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func testCertificate(namespace, name string, spec map[string]interface{}, conditions ...interface{}) runtime.Object {
	u := &unstructured.Unstructured{Object: map[string]interface{}{"spec": spec}}
	if len(conditions) > 0 {
		u.Object["status"] = map[string]interface{}{"conditions": conditions}
	}
	u.SetAPIVersion("cert-manager.io/v1")
	u.SetKind("Certificate")
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

func testCondition(conditionType, status, reason, message string) interface{} {
	return map[string]interface{}{"type": conditionType, "status": status, "reason": reason, "message": message}
}

func TestCertificatesForHost(t *testing.T) {
	dnsNames := func(names ...interface{}) map[string]interface{} {
		return map[string]interface{}{"dnsNames": names}
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"},
		testCertificate("plrl-console", "issuing", dnsNames("console.example.com"),
			testCondition("Issuing", "True", "DoesNotExist", "Issuing certificate as Secret does not exist"),
			testCondition("Ready", "False", "DoesNotExist", "Issuing certificate as Secret does not exist")),
		testCertificate("plrl-console", "ready", dnsNames("other.example.com", "console.example.com"),
			testCondition("Ready", "True", "Ready", "Certificate is up to date and has not expired")),
		testCertificate("plrl-console", "failed", dnsNames("console.example.com"),
			testCondition("Ready", "False", "DoesNotExist", "Issuing certificate as Secret does not exist"),
			testCondition("Issuing", "False", "Failed", "The certificate request has failed to complete and will be retried")),
		// a failed renewal leaves the old certificate valid, so it still counts as ready
		testCertificate("plrl-console", "failed-renewal", dnsNames("console.example.com"),
			testCondition("Ready", "True", "Ready", "Certificate is up to date and has not expired"),
			testCondition("Issuing", "False", "Failed", "The certificate request has failed to complete and will be retried")),
		testCertificate("plrl-console", "new", dnsNames("console.example.com")),
		testCertificate("plrl-console", "wildcard", dnsNames("*.example.com")),
		testCertificate("plrl-console", "common-name", map[string]interface{}{"commonName": "Console.Example.com"}),
		testCertificate("plrl-console", "kas", dnsNames("kas.example.com")),
		testCertificate("plrl-console", "deep-wildcard", dnsNames("*.com", "*.console.example.com")),
		testCertificate("other", "ready", dnsNames("console.example.com")),
	)

	certs, err := CertificatesForHost(context.Background(), dyn, "plrl-console", "console.example.com")
	assert.NoError(t, err)
	assert.Equal(t, []Certificate{
		{Name: "common-name"},
		{Name: "failed", Failed: true, Message: "The certificate request has failed to complete and will be retried"},
		{Name: "failed-renewal", Ready: true, Message: "Certificate is up to date and has not expired"},
		{Name: "issuing", Message: "Issuing certificate as Secret does not exist"},
		{Name: "new"},
		{Name: "ready", Ready: true, Message: "Certificate is up to date and has not expired"},
		{Name: "wildcard"},
	}, certs)

	certs, err = CertificatesForHost(context.Background(), dyn, "plrl-console", "missing.example.org")
	assert.NoError(t, err)
	assert.Empty(t, certs)
}
