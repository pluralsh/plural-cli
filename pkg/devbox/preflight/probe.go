package preflight

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
)

const (
	// ProbeImage is busybox 1.37.0, pinned by its multi-arch index digest.
	ProbeImage     = "busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
	probeLabel     = "plural.sh/devbox-probe"
	probeNamespace = metav1.NamespaceSystem
	probeTimeout   = 3 * time.Minute
)

// probeScript reads the host through hostNetwork (so /proc/sys/net is the host's) and read-only hostPath mounts, and
// prints key=value lines. Free disk is that of the filesystem holding /var/lib/ate, where Agent Substrate keeps
// devbox homes, snapshots and root filesystems, or /var/lib before Substrate creates it (bind mounts carry the
// mounts below them, so a separate /var/lib/ate disk shows).
const probeScript = `set -u
if [ -c /host/dev/kvm ]; then echo kvm=1; else echo kvm=0; fi
echo proxy_arp=$(cat /proc/sys/net/ipv4/conf/all/proxy_arp 2>/dev/null || echo 0)
d=/host/var/lib/ate; [ -d "$d" ] || d=/host/var/lib
echo disk_free_kb=$(df -Pk "$d" | awk 'NR==2 {print $4}')
`

// Probe is what the probe pod found on the host.
type Probe struct {
	KVM      bool
	ProxyARP bool
	DiskFree resource.Quantity
}

// ParseProbe reads the probe pod's output.
func ParseProbe(out string) (*Probe, error) {
	values := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		if k, v, ok := strings.Cut(strings.TrimSpace(scanner.Text()), "="); ok {
			values[k] = v
		}
	}
	for _, key := range []string{"kvm", "proxy_arp", "disk_free_kb"} {
		if _, ok := values[key]; !ok {
			return nil, fmt.Errorf("host probe output lacks %s: %q", key, out)
		}
	}
	kb, err := strconv.ParseInt(values["disk_free_kb"], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("host probe reported free disk %q: %w", values["disk_free_kb"], err)
	}
	return &Probe{
		KVM:      values["kvm"] == "1",
		ProxyARP: values["proxy_arp"] != "0",
		DiskFree: *resource.NewQuantity(kb*1024, resource.BinarySI),
	}, nil
}

func probePod(node string) *corev1.Pod {
	readOnly := true
	hostPath := func(name, path string) (corev1.Volume, corev1.VolumeMount) {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: path}}},
			corev1.VolumeMount{Name: name, MountPath: "/host" + path, ReadOnly: readOnly}
	}
	devVol, devMount := hostPath("dev", "/dev")
	libVol, libMount := hostPath("var-lib", "/var/lib")

	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "plural-devbox-probe-",
			Namespace:    probeNamespace,
			Labels:       map[string]string{probeLabel: "true"},
		},
		Spec: corev1.PodSpec{
			NodeName:      node,
			HostNetwork:   true,
			RestartPolicy: corev1.RestartPolicyNever,
			// As nobody: reading /var/lib's free space and /dev/kvm's type needs no access to root-owned files there.
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   new(true),
				RunAsUser:      new(int64(65534)),
				RunAsGroup:     new(int64(65534)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Tolerations: []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			Containers: []corev1.Container{{
				Name:         "probe",
				Image:        ProbeImage,
				Command:      []string{"sh", "-c", probeScript},
				VolumeMounts: []corev1.VolumeMount{devMount, libMount},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(false),
					ReadOnlyRootFilesystem:   new(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			}},
			Volumes: []corev1.Volume{devVol, libVol},
		},
	}
}

// ErrProbeRejected is returned when the cluster's admission policy refuses the probe pod.
var ErrProbeRejected = errors.New("the cluster rejected the host probe pod (it needs hostNetwork and read-only hostPath mounts)")

// RunProbe runs the probe pod on node and returns its output. The pod is deleted afterwards.
func RunProbe(ctx context.Context, client kubernetes.Interface, node string) (string, error) {
	pods := client.CoreV1().Pods(probeNamespace)
	pod, err := pods.Create(ctx, probePod(node), metav1.CreateOptions{})
	if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
		return "", fmt.Errorf("%w: %w", ErrProbeRejected, err)
	}
	if err != nil {
		return "", fmt.Errorf("creating the host probe pod: %w", err)
	}
	defer func() {
		// Bounded and independent of ctx, so a Ctrl-C still cleans the pod up without hanging.
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = pods.Delete(cleanup, pod.Name, metav1.DeleteOptions{GracePeriodSeconds: new(int64(0))})
	}()

	var phase corev1.PodPhase
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, probeTimeout, true, func(ctx context.Context) (bool, error) {
		p, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		phase = p.Status.Phase
		return phase == corev1.PodSucceeded || phase == corev1.PodFailed, nil
	})
	if err != nil {
		return "", fmt.Errorf("waiting for the host probe pod %s/%s (phase %q): %w", probeNamespace, pod.Name, phase, err)
	}

	logs, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{}).Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the host probe's output: %w", err)
	}
	defer logs.Close()
	out, err := io.ReadAll(logs)
	if err != nil {
		return "", err
	}
	if phase == corev1.PodFailed {
		return "", fmt.Errorf("the host probe failed: %s", strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func probeFix(err error) string {
	if errors.Is(err, ErrProbeRejected) {
		return "Allow the pod in kube-system, or re-run with --skip-checks, --sandbox and --disk-budget set explicitly."
	}
	return "Check that the node can pull " + ProbeImage + " and re-run."
}
