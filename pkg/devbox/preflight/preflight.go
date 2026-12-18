// Package preflight checks a device cluster before `plural devbox up` registers it: the Kubernetes version and APIs
// Agent Substrate needs, the node, and (through a short-lived probe pod) the host's /dev/kvm, sysctls and disk.
// Every failure says how to fix it; nothing here changes the host.
package preflight

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
)

type Severity string

const (
	Fail Severity = "fail"
	Warn Severity = "warn"
	Pass Severity = "ok"
)

type Result struct {
	Check    string
	Severity Severity
	Message  string
	// Fix says how to resolve a failure or warning.
	Fix string
}

// Sandbox classes a runner can use.
const (
	SandboxAuto    = "auto"
	SandboxMicroVM = "microvm"
	SandboxGVisor  = "gvisor"
)

// Minimums for one devbox next to k3s, Agent Substrate and the agent. Most Substrate pods set no requests, so these
// come from measuring a running device; below the warning levels one default-sized devbox may not fit.
var (
	MinMemory  = resource.MustParse("6Gi")
	WarnMemory = resource.MustParse("12Gi")
	MinDisk    = resource.MustParse("35Gi") // one gVisor devbox at the default sizes, with the operator's 20% reserve
	WarnDisk   = resource.MustParse("60Gi")
)

// Match WSL and WSL2 release markers without treating e.g. "awslinux" as WSL.
var wslKernel = regexp.MustCompile(`(?i)microsoft|(^|[^a-z])wsl([^a-z]|$)`)

// Node is what the checks learned about the device's node.
type Node struct {
	Name     string
	Arch     string
	CPU      resource.Quantity
	Memory   resource.Quantity
	KVM      bool
	ProxyARP bool
	DiskFree resource.Quantity
	Probed   bool
	WSL      bool
}

type Report struct {
	Results []Result
	Node    *Node
	// Sandbox is the runner sandbox class the device supports, resolved from Options.Sandbox.
	Sandbox string
}

// Failed reports whether any check failed.
func (r *Report) Failed() bool {
	for _, res := range r.Results {
		if res.Severity == Fail {
			return true
		}
	}
	return false
}

func (r *Report) add(check string, sev Severity, msg, fix string) {
	r.Results = append(r.Results, Result{Check: check, Severity: sev, Message: msg, Fix: fix})
}

type Options struct {
	// Sandbox is auto, microvm or gvisor.
	Sandbox string
	// SkipProbe skips the host probe pod, for clusters whose admission policy rejects it.
	SkipProbe bool
	// SkipWSLProbe skips the host probe on WSL when the caller only needs it for automatic disk sizing.
	SkipWSLProbe bool
	// SubstrateInstalled is set on re-runs, once the project's Agent Substrate (with its own CloudNativePG) is here.
	SubstrateInstalled bool
}

// Run checks the cluster behind client.
func Run(ctx context.Context, client kubernetes.Interface, opts Options) (*Report, error) {
	r := &Report{}

	if err := checkVersion(r, client); err != nil {
		return nil, err
	}
	if otherCNPG(ctx, client, opts.SubstrateInstalled) {
		r.add("CloudNativePG", Warn, "CloudNativePG is already installed, and Agent Substrate bundles its own operator; the two can conflict",
			"Use a cluster without CloudNativePG, or uninstall it first.")
	}

	node, err := checkNode(ctx, r, client)
	if err != nil {
		return nil, err
	}
	r.Node = node
	if node == nil {
		return r, nil
	}
	switch {
	case opts.SkipWSLProbe && node.WSL:
		r.add("host probe", Warn, "skipped: the WSL virtual disk does not show Windows drive free space", "")
	case opts.SkipProbe:
		r.add("host probe", Warn, "skipped: /dev/kvm, sysctls and free disk weren't checked", "")
	default:
		out, err := RunProbe(ctx, client, node.Name)
		if err != nil {
			r.add("host probe", Fail, err.Error(), probeFix(err))
		} else if probe, err := ParseProbe(out); err != nil {
			r.add("host probe", Fail, err.Error(), "")
		} else {
			node.Probed, node.KVM, node.ProxyARP, node.DiskFree = true, probe.KVM, probe.ProxyARP, probe.DiskFree
			checkDisk(r, node)
		}
	}
	r.Sandbox = resolveSandbox(r, node, opts.Sandbox)
	return r, nil
}

func checkVersion(r *Report, client kubernetes.Interface) error {
	info, err := client.Discovery().ServerVersion()
	if err != nil {
		return fmt.Errorf("can't reach the cluster's API server: %w", err)
	}
	v, err := semver.NewVersion(strings.TrimPrefix(info.GitVersion, "v"))
	if err != nil {
		r.add("Kubernetes version", Fail, fmt.Sprintf("can't parse server version %q", info.GitVersion), "")
		return nil
	}
	core, _ := semver.NewVersion(fmt.Sprintf("%d.%d.%d", v.Major(), v.Minor(), v.Patch()))
	if core.LessThan(k3s.MinVersion) {
		r.add("Kubernetes version", Fail, fmt.Sprintf("Kubernetes %s is older than %s", info.GitVersion, k3s.MinVersion),
			"Agent Substrate needs the pod certificate APIs, which are on by default from Kubernetes 1.37. Upgrade the cluster (for k3s, install k3s v1.37 or newer).")
		return nil
	}
	r.add("Kubernetes version", Pass, info.GitVersion, "")
	return nil
}

// otherCNPG reports whether a CloudNativePG operator other than Agent Substrate's own runs here: one labelled as
// CloudNativePG's chart and manifests label it, outside Agent Substrate's release. CRDs alone don't count:
// uninstalling Agent Substrate leaves its CRDs behind, and a reinstall reuses them. An operator installed without
// that label goes unnoticed. Without the right to list Deployments the CRDs are all there is to go on, except on a
// re-run, where they're Agent Substrate's.
func otherCNPG(ctx context.Context, client kubernetes.Interface, substrateInstalled bool) bool {
	deploys, err := client.AppsV1().Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=cloudnative-pg"})
	if err != nil {
		return !substrateInstalled && served(client, "postgresql.cnpg.io/v1", "clusters")
	}
	for _, d := range deploys.Items {
		if d.Namespace != bootstrap.SubstrateNamespace || d.Labels["app.kubernetes.io/instance"] != bootstrap.SubstrateService {
			return true
		}
	}
	return false
}

func served(client kubernetes.Interface, groupVersion, resource string) bool {
	list, err := client.Discovery().ServerResourcesForGroupVersion(groupVersion)
	if err != nil {
		return false
	}
	for _, res := range list.APIResources {
		if res.Name == resource {
			return true
		}
	}
	return false
}

func checkNode(ctx context.Context, r *Report, client kubernetes.Interface) (*Node, error) {
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsForbidden(err) {
			r.add("node", Fail, "can't list nodes: "+err.Error(), "Use a kubeconfig with cluster-admin rights; the agent install needs them too.")
			return nil, nil
		}
		return nil, err
	}
	var ready []corev1.Node
	for _, n := range nodes.Items {
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				ready = append(ready, n)
			}
		}
	}
	switch {
	case len(ready) == 0:
		r.add("node", Fail, "no Ready node", "Wait for the node to become Ready, then re-run.")
		return nil, nil
	case len(nodes.Items) > 1:
		r.add("node", Fail, fmt.Sprintf("the cluster has %d nodes; devbox devices are single-node clusters", len(nodes.Items)),
			"Use a single-node cluster. Multi-node clusters run devboxes through a regular Agent Substrate install instead.")
		return nil, nil
	}

	n := ready[0]
	node := &Node{
		Name:   n.Name,
		Arch:   n.Status.NodeInfo.Architecture,
		WSL:    wslKernel.MatchString(n.Status.NodeInfo.KernelVersion),
		CPU:    n.Status.Allocatable[corev1.ResourceCPU],
		Memory: n.Status.Allocatable[corev1.ResourceMemory],
	}
	switch node.Arch {
	case "amd64", "arm64":
		r.add("architecture", Pass, node.Arch, "")
	default:
		r.add("architecture", Fail, fmt.Sprintf("%s isn't supported", node.Arch), "Devboxes run on amd64 and arm64 nodes.")
	}
	switch {
	case node.Memory.Cmp(MinMemory) < 0:
		r.add("memory", Fail, fmt.Sprintf("%s allocatable, below the %s minimum", node.Memory.String(), MinMemory.String()),
			"k3s, Agent Substrate and one devbox need at least "+MinMemory.String()+".")
	case node.Memory.Cmp(WarnMemory) < 0:
		r.add("memory", Warn, fmt.Sprintf("%s allocatable: room for one small devbox at a time", node.Memory.String()), "")
	default:
		r.add("memory", Pass, node.Memory.String()+" allocatable", "")
	}
	return node, nil
}

func checkDisk(r *Report, node *Node) {
	free := node.DiskFree
	switch {
	case free.Cmp(MinDisk) < 0:
		r.add("disk", Fail, fmt.Sprintf("%s free under /var/lib/ate, below the %s minimum", free.String(), MinDisk.String()),
			"Devbox homes, snapshots and images all live on this disk. Free up space or add a larger disk.")
	case free.Cmp(WarnDisk) < 0 && node.WSL:
		r.add("disk", Warn, fmt.Sprintf("Only %s free on the WSL virtual disk. Snapshots can quickly fill it.", free.String()),
			"Check --disk-budget against free space on the Windows drive and other runners' budgets.")
	case free.Cmp(WarnDisk) < 0:
		r.add("disk", Warn, fmt.Sprintf("%s free under /var/lib/ate: snapshots fill it quickly", free.String()), "")
	case !node.WSL:
		r.add("disk", Pass, free.String()+" free under /var/lib/ate", "")
	}
}

func resolveSandbox(r *Report, node *Node, requested string) string {
	if requested == "" {
		requested = SandboxAuto
	}
	if !node.Probed {
		if requested == SandboxAuto {
			r.add("sandbox", Warn, "KVM wasn't probed, so runners use gvisor", "Pass --sandbox microvm if the node has /dev/kvm.")
			return SandboxGVisor
		}
		return requested
	}

	sandbox := requested
	if requested == SandboxAuto {
		sandbox = SandboxGVisor
		if node.KVM {
			sandbox = SandboxMicroVM
		}
	}
	switch {
	case sandbox == SandboxMicroVM && !node.KVM:
		r.add("sandbox", Fail, "microvm needs /dev/kvm, which the node doesn't have", kvmFix)
	case sandbox == SandboxGVisor && !node.ProxyARP:
		r.add("sandbox", Fail, "gvisor needs proxy ARP for pod-to-pod networking, and net.ipv4.conf.all.proxy_arp is 0",
			"Run `sudo sysctl -w net.ipv4.conf.all.proxy_arp=1` and persist it in /etc/sysctl.d/.")
	case sandbox == SandboxGVisor && requested == SandboxAuto:
		r.add("sandbox", Warn, "no /dev/kvm, so runners use gvisor, which can't run Docker inside devboxes", kvmFix)
	default:
		r.add("sandbox", Pass, sandbox, "")
	}
	return sandbox
}

const kvmFix = "For microvm sandboxes, enable KVM: load the kvm module (kvm_intel, kvm_amd or the arm64 build-in) and check /dev/kvm exists. " +
	"In a VM, turn on nested virtualization (Lima on macOS needs an M3 or newer Mac with macOS 15+)."
