package preflight

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
)

func node(name, arch, memory string, ready bool) *corev1.Node {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			NodeInfo:    corev1.NodeSystemInfo{Architecture: arch},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse(memory)},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}},
		},
	}
}

func cluster(t *testing.T, gitVersion string, nodes ...*corev1.Node) *fake.Clientset {
	t.Helper()
	client := fake.NewClientset()
	for _, n := range nodes {
		require.NoError(t, client.Tracker().Add(n))
	}
	disc := client.Discovery().(*fakediscovery.FakeDiscovery)
	disc.FakedServerVersion = &version.Info{GitVersion: gitVersion}
	return client
}

func find(r *Report, check string) Result {
	for _, res := range r.Results {
		if res.Check == check {
			return res
		}
	}
	return Result{}
}

func TestRunHealthyCluster(t *testing.T) {
	client := cluster(t, "v1.37.2+k3s1", node("orin", "arm64", "16Gi", true))
	r, err := Run(context.Background(), client, Options{SkipProbe: true, Sandbox: SandboxGVisor})
	require.NoError(t, err)
	assert.False(t, r.Failed(), "%+v", r.Results)
	assert.Equal(t, "arm64", r.Node.Arch)
	assert.Equal(t, "orin", r.Node.Name)
	assert.Equal(t, SandboxGVisor, r.Sandbox)
	assert.Equal(t, Warn, find(r, "host probe").Severity)
}

func TestDiskCheckUsesTargetKernel(t *testing.T) {
	for _, tc := range []struct {
		kernel string
		wsl    bool
	}{
		{"6.18.58.1-microsoft-standard-WSL2", true},
		{"4.4.0-19041-Microsoft", true},
		{"6.12.0-custom-wsl2", true},
		{"6.12.0-awslinux", false},
		{"6.8.0-generic", false},
	} {
		t.Run(tc.kernel, func(t *testing.T) {
			n := node("device", "amd64", "16Gi", true)
			n.Status.NodeInfo.KernelVersion = tc.kernel
			r, err := Run(t.Context(), cluster(t, "v1.37.2", n), Options{SkipProbe: true})
			require.NoError(t, err)
			require.Equal(t, tc.wsl, r.Node.WSL)
			r.Node.DiskFree = resource.MustParse("941Gi")
			checkDisk(r, r.Node)
			disk := find(r, "disk")
			if tc.wsl {
				assert.Empty(t, disk, "ample virtual disk space does not report Windows capacity")
			} else {
				assert.Equal(t, Pass, disk.Severity)
			}
		})
	}
}

func TestSkipWSLProbe(t *testing.T) {
	n := node("device", "amd64", "16Gi", true)
	n.Status.NodeInfo.KernelVersion = "6.18.58.1-microsoft-standard-WSL2"
	client := cluster(t, "v1.37.2", n)
	report, err := Run(t.Context(), client, Options{SkipWSLProbe: true})
	require.NoError(t, err)
	require.True(t, report.Node.WSL)
	require.False(t, report.Node.Probed)
	for _, action := range client.Actions() {
		assert.False(t, action.Matches("create", "pods"), "the probe cannot supply a WSL budget")
	}
}

func TestWSLVirtualDiskThresholds(t *testing.T) {
	r := &Report{}
	checkDisk(r, &Node{WSL: true, DiskFree: resource.MustParse("10Gi")})
	assert.Equal(t, Fail, find(r, "disk").Severity)

	r = &Report{}
	checkDisk(r, &Node{WSL: true, DiskFree: resource.MustParse("40Gi")})
	disk := find(r, "disk")
	assert.Equal(t, Warn, disk.Severity)
	assert.Contains(t, disk.Message, "40Gi")
	assert.Contains(t, disk.Message, "Snapshots")
	assert.Contains(t, disk.Fix, "Windows drive")
}

func TestRunOldCluster(t *testing.T) {
	client := cluster(t, "v1.32.3+k3s1", node("box", "amd64", "16Gi", true))
	r, err := Run(context.Background(), client, Options{SkipProbe: true})
	require.NoError(t, err)
	assert.True(t, r.Failed())
	assert.Equal(t, Fail, find(r, "Kubernetes version").Severity)
}

func TestRunNodeChecks(t *testing.T) {
	tests := []struct {
		name  string
		nodes []*corev1.Node
		check string
		want  Severity
	}{
		{name: "not ready", nodes: []*corev1.Node{node("a", "amd64", "16Gi", false)}, check: "node", want: Fail},
		{name: "multi-node", nodes: []*corev1.Node{node("a", "amd64", "16Gi", true), node("b", "amd64", "16Gi", true)}, check: "node", want: Fail},
		{name: "too little memory", nodes: []*corev1.Node{node("a", "amd64", "4Gi", true)}, check: "memory", want: Fail},
		{name: "8GB device", nodes: []*corev1.Node{node("a", "arm64", "7600Mi", true)}, check: "memory", want: Warn},
		{name: "unsupported arch", nodes: []*corev1.Node{node("a", "riscv64", "16Gi", true)}, check: "architecture", want: Fail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := Run(context.Background(), cluster(t, "v1.37.2", tt.nodes...), Options{SkipProbe: true})
			require.NoError(t, err)
			assert.Equal(t, tt.want, find(r, tt.check).Severity, "%+v", r.Results)
		})
	}
}

func TestRunDetectsCNPG(t *testing.T) {
	cnpg := func(namespace, release string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "cnpg-" + release, Namespace: namespace, Labels: map[string]string{
			"app.kubernetes.io/name": "cloudnative-pg", "app.kubernetes.io/instance": release,
		}}}
	}
	run := func(client *fake.Clientset, substrateInstalled bool) Result {
		r, err := Run(context.Background(), client, Options{SkipProbe: true, SubstrateInstalled: substrateInstalled})
		require.NoError(t, err)
		return find(r, "CloudNativePG")
	}
	withCRDs := func() *fake.Clientset {
		client := cluster(t, "v1.37.2", node("a", "amd64", "16Gi", true))
		disc := client.Discovery().(*fakediscovery.FakeDiscovery)
		disc.Resources = append(disc.Resources, &metav1.APIResourceList{GroupVersion: "postgresql.cnpg.io/v1", APIResources: []metav1.APIResource{{Name: "clusters"}}})
		return client
	}

	// Agent Substrate's own operator, and CRDs a removed Agent Substrate left behind, aren't another CloudNativePG.
	client := withCRDs()
	require.NoError(t, client.Tracker().Add(cnpg(bootstrap.SubstrateNamespace, bootstrap.SubstrateService)))
	assert.Empty(t, run(client, false).Check)

	// Another release is, even in Agent Substrate's namespace, and so is one anywhere else.
	other := withCRDs()
	require.NoError(t, other.Tracker().Add(cnpg(bootstrap.SubstrateNamespace, "mine")))
	assert.Equal(t, Warn, run(other, false).Severity)
	require.NoError(t, client.Tracker().Add(cnpg("cnpg-system", "cnpg")))
	assert.Equal(t, Warn, run(client, false).Severity)

	// Without listing Deployments (forbidden, or any other error), the CRDs decide on a first run; on a re-run
	// they're Agent Substrate's own.
	for _, listErr := range []error{
		apierrors.NewForbidden(appsv1.Resource("deployments"), "", nil),
		apierrors.NewInternalError(errors.New("etcd timeout")),
	} {
		blind := withCRDs()
		blind.PrependReactor("list", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, listErr
		})
		assert.Equal(t, Warn, run(blind, false).Severity, "%v", listErr)
		assert.Empty(t, run(blind, true).Check, "%v", listErr)
	}
}

func TestParseProbe(t *testing.T) {
	p, err := ParseProbe("kvm=1\nproxy_arp=1\ndisk_free_kb=104857600\n")
	require.NoError(t, err)
	assert.True(t, p.KVM)
	assert.True(t, p.ProxyARP)
	assert.Equal(t, "100Gi", p.DiskFree.String())

	p, err = ParseProbe("kvm=0\nproxy_arp=0\ndisk_free_kb=1024\n")
	require.NoError(t, err)
	assert.False(t, p.KVM)
	assert.False(t, p.ProxyARP)

	_, err = ParseProbe("kvm=1\n")
	assert.ErrorContains(t, err, "lacks proxy_arp")
	_, err = ParseProbe("kvm=1\nproxy_arp=1\ndisk_free_kb=\n")
	assert.Error(t, err)
}

func TestResolveSandbox(t *testing.T) {
	probed := func(kvm, proxyARP bool) *Node { return &Node{Probed: true, KVM: kvm, ProxyARP: proxyARP} }
	tests := []struct {
		name      string
		node      *Node
		requested string
		want      string
		severity  Severity
	}{
		{name: "auto with kvm", node: probed(true, false), requested: SandboxAuto, want: SandboxMicroVM, severity: Pass},
		{name: "auto without kvm", node: probed(false, true), requested: "", want: SandboxGVisor, severity: Warn},
		{name: "microvm without kvm", node: probed(false, true), requested: SandboxMicroVM, want: SandboxMicroVM, severity: Fail},
		{name: "gvisor without proxy arp", node: probed(true, false), requested: SandboxGVisor, want: SandboxGVisor, severity: Fail},
		{name: "unprobed auto", node: &Node{}, requested: SandboxAuto, want: SandboxGVisor, severity: Warn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Report{}
			assert.Equal(t, tt.want, resolveSandbox(r, tt.node, tt.requested))
			assert.Equal(t, tt.severity, find(r, "sandbox").Severity)
		})
	}
}

func TestProbePodIsReadOnly(t *testing.T) {
	pod := probePod("orin")
	assert.Equal(t, "orin", pod.Spec.NodeName)
	assert.True(t, pod.Spec.HostNetwork)
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		assert.True(t, m.ReadOnly, m.Name)
	}
	sc := pod.Spec.Containers[0].SecurityContext
	assert.False(t, *sc.AllowPrivilegeEscalation)
	assert.Nil(t, sc.Privileged)
	assert.True(t, *pod.Spec.SecurityContext.RunAsNonRoot)
	assert.Equal(t, int64(65534), *pod.Spec.SecurityContext.RunAsUser)
}
