package kubernetes

import (
	"context"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

// Certificate is the issuance state of a cert-manager Certificate.
type Certificate struct {
	Name  string
	Ready bool
	// Failed is set when the last issuance attempt failed. cert-manager only retries
	// after a backoff of an hour or more, so waiting on it is pointless.
	Failed bool
	// Message says why the certificate isn't ready: the failure reason when Failed,
	// otherwise the Ready condition's message.
	Message string
}

// CertificatesForHost lists the cert-manager Certificates in namespace that cover host.
// It fails if cert-manager isn't installed.
func CertificatesForHost(ctx context.Context, dyn dynamic.Interface, namespace, host string) ([]Certificate, error) {
	list, err := dyn.Resource(certificateGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	certs := make([]Certificate, 0)
	for _, item := range list.Items {
		if !coversHost(item, host) {
			continue
		}

		cert := Certificate{Name: item.GetName()}
		ready, _ := condition(item, "Ready")
		cert.Ready = ready["status"] == "True"
		cert.Message, _ = ready["message"].(string)

		// Ready stays True while a renewal fails, as the old certificate is still valid.
		if issuing, ok := condition(item, "Issuing"); ok && !cert.Ready &&
			issuing["status"] == "False" && issuing["reason"] == "Failed" {
			cert.Failed = true
			if message, _ := issuing["message"].(string); message != "" {
				cert.Message = message
			}
		}

		certs = append(certs, cert)
	}
	sort.Slice(certs, func(i, j int) bool { return certs[i].Name < certs[j].Name })
	return certs, nil
}

// coversHost reports whether the certificate is for host, either by exact name or by a
// wildcard, which matches exactly one leading label.
func coversHost(item unstructured.Unstructured, host string) bool {
	names, _, _ := unstructured.NestedStringSlice(item.Object, "spec", "dnsNames")
	if commonName, _, _ := unstructured.NestedString(item.Object, "spec", "commonName"); commonName != "" {
		names = append(names, commonName)
	}

	_, parent, hasParent := strings.Cut(host, ".")
	for _, name := range names {
		if strings.EqualFold(name, host) {
			return true
		}
		if wildcard, ok := strings.CutPrefix(name, "*."); ok && hasParent && strings.EqualFold(wildcard, parent) {
			return true
		}
	}
	return false
}

func condition(item unstructured.Unstructured, conditionType string) (map[string]interface{}, bool) {
	conditions, _, _ := unstructured.NestedSlice(item.Object, "status", "conditions")
	for _, c := range conditions {
		if cond, ok := c.(map[string]interface{}); ok && cond["type"] == conditionType {
			return cond, true
		}
	}

	return nil, false
}
