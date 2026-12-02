// Package k3s runs the device cluster of `plural devbox up` on Linux: a k3s server from the k3s binary the user
// installed, as the CLI's own systemd unit with its own config, data directory and kubeconfig, so an existing k3s
// install isn't touched. The CLI never downloads k3s; without a usable binary it prints install guidance.
package k3s

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

const (
	// Unit is the CLI's systemd unit. Its presence marks that this machine has a devbox setup.
	Unit     = "plural-devbox-k3s.service"
	UnitPath = "/etc/systemd/system/" + Unit
	// ConfigDir holds the k3s config and the root-owned kubeconfig k3s writes.
	ConfigDir      = "/etc/plural-devbox"
	ConfigPath     = ConfigDir + "/k3s-config.yaml"
	KubeconfigPath = ConfigDir + "/kubeconfig.yaml"
	// StateDir is the root-owned marker directory; DataDir, k3s's data, lives in it.
	StateDir = "/var/lib/plural-devbox"
	DataDir  = StateDir + "/k3s"
	// SysctlPath persists the sysctls gVisor needs across reboots.
	SysctlPath = "/etc/sysctl.d/90-plural-devbox.conf"
	// SubstrateDir is where Agent Substrate keeps devboxes' data, snapshots and images on the host, outside the data dir.
	SubstrateDir = "/var/lib/ate"

	// PinnedVersion is the k3s release the install guidance names.
	PinnedVersion = "v1.37.2+k3s1"
)

// MinVersion is the oldest Kubernetes that serves the pod certificate APIs agent-substrate needs without feature
// gates.
var MinVersion = semver.MustParse("1.37.0")

var versionPattern = regexp.MustCompile(`k3s version (v[0-9][^\s]*)`)

// ParseVersion reads the version from `k3s --version`.
func ParseVersion(out string) (string, error) {
	m := versionPattern.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("can't read the k3s version from %q", strings.TrimSpace(out))
	}
	return m[1], nil
}

// Supported reports whether a k3s version (v1.37.2+k3s1) is new enough.
func Supported(version string) (bool, error) {
	v, err := semver.NewVersion(strings.TrimPrefix(version, "v"))
	if err != nil {
		return false, err
	}
	core, _ := semver.NewVersion(fmt.Sprintf("%d.%d.%d", v.Major(), v.Minor(), v.Patch()))
	return !core.LessThan(MinVersion), nil
}

// Binary is the k3s on PATH and its version.
type Binary struct {
	Path    string
	Version string
}

// ErrNotInstalled is returned when there is no k3s on PATH.
var ErrNotInstalled = errors.New("k3s is not installed")

// safePath is what the unit's ExecStart may contain without quoting: systemd would split on spaces and expand '%'.
var safePath = regexp.MustCompile(`^/[A-Za-z0-9._+/-]+$`)

// FindBinary looks up k3s on PATH, resolves symlinks, and checks that root may safely run it (see checkRootOwned)
// and its version.
func FindBinary() (*Binary, error) {
	path, err := exec.LookPath("k3s")
	if err != nil {
		return nil, ErrNotInstalled
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return nil, err
	}
	if !safePath.MatchString(path) {
		return nil, fmt.Errorf("k3s is at %q; the devbox unit needs a path of letters, digits and ._+-/ only. Install k3s to /usr/local/bin", path)
	}
	if err := checkRootOwned(path); err != nil {
		return nil, fmt.Errorf("the devbox cluster runs k3s as root, so it must be a root-owned binary nobody else can change: %w. "+
			"Install k3s to /usr/local/bin (its installer's default) and make sure that's what's first on PATH", err)
	}
	out, err := exec.Command(path, "--version").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("running %s --version: %w", path, err)
	}
	version, err := ParseVersion(string(out))
	if err != nil {
		return nil, err
	}
	return &Binary{Path: path, Version: version}, nil
}

// InstallGuidance tells the user how to get a supported k3s binary, without the CLI installing anything.
func InstallGuidance(found string) string {
	var b strings.Builder
	if found != "" {
		fmt.Fprintf(&b, "k3s %s is installed, but devboxes need k3s %s or newer (Kubernetes %s+ serves the pod certificate APIs Agent Substrate uses).\n", found, MinVersion, MinVersion)
	} else {
		b.WriteString("plural devbox up runs the device cluster with k3s, which isn't installed.\n")
	}
	b.WriteString("Install only the k3s binary (the CLI runs it as its own service), then re-run plural devbox up:\n\n")
	fmt.Fprintf(&b, "  curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION=%s INSTALL_K3S_SKIP_ENABLE=true INSTALL_K3S_SKIP_START=true sh -\n\n", PinnedVersion)
	b.WriteString("See https://docs.k3s.io/installation for other ways to install it.\n")
	return b.String()
}

// RenderConfig is the k3s server config for the CLI's unit. A private --config keeps k3s from also loading
// /etc/rancher/k3s/config.yaml from another install.
func RenderConfig() string {
	return fmt.Sprintf(`# Written by plural devbox up. k3s server for this device's devbox cluster.
data-dir: %s
write-kubeconfig: %s
write-kubeconfig-mode: "0600"
# Devboxes need no ingress controller or service load balancer.
disable:
  - traefik
  - servicelb
# One node needs no overlay: host-gw doesn't open flannel's unauthenticated VXLAN port (UDP 8472) on the host.
flannel-backend: host-gw
`, DataDir, KubeconfigPath)
}

// ownerPrefix starts the unit's line naming the user whose devbox setup it is.
const ownerPrefix = "# Owner: uid "

// RenderUnit is the systemd unit for k3sPath, modelled on the one k3s's installer writes. It records the uid of the
// user whose setup it is: the unit is machine-wide, and only that user's up and down --purge may use or remove it.
func RenderUnit(k3sPath string, owner int) string {
	return fmt.Sprintf(`# Written by plural devbox up. Remove it with plural devbox down --purge.
`+ownerPrefix+`%d
[Unit]
Description=Plural devbox cluster (k3s)
Documentation=https://docs.plural.sh
Wants=network-online.target
After=network-online.target

[Install]
WantedBy=multi-user.target

[Service]
Type=notify
KillMode=process
Delegate=yes
LimitNOFILE=1048576
LimitNPROC=infinity
LimitCORE=infinity
TasksMax=infinity
TimeoutStartSec=0
Restart=always
RestartSec=5s
ExecStartPre=-/sbin/modprobe br_netfilter
ExecStartPre=-/sbin/modprobe overlay
# Agent Substrate's atelet mounts /var/lib/ate with bidirectional propagation, which needs / to be a shared mount.
# systemd makes it shared on most hosts; WSL doesn't.
ExecStartPre=-/bin/mount --make-rshared /
ExecStart=%s server --config %s
`, owner, k3sPath, ConfigPath)
}

// UnitOwner reads the uid recorded in the installed unit; ok is false when there's no unit or no owner line.
func UnitOwner() (uid int, ok bool) {
	data, err := os.ReadFile(UnitPath)
	if err != nil {
		return 0, false
	}
	return ownerOf(string(data))
}

func ownerOf(unit string) (uid int, ok bool) {
	for _, line := range strings.Split(unit, "\n") {
		if rest, found := strings.CutPrefix(line, ownerPrefix); found {
			uid, err := strconv.Atoi(strings.TrimSpace(rest))
			return uid, err == nil
		}
	}
	return 0, false
}

// RenderSysctl persists the sysctls the gVisor sandbox needs (loopback pod-to-pod networking).
func RenderSysctl() string {
	return "# Written by plural devbox up: gVisor sandboxes need proxy ARP/NDP.\nnet.ipv4.conf.all.proxy_arp = 1\nnet.ipv6.conf.all.proxy_ndp = 1\n"
}

// Step is one command run as root, with optional stdin.
type Step struct {
	Description string
	Args        []string
	Stdin       string
}

// String is the step as a shell command, quoted so it runs the same when pasted (--print-root-steps).
func (s Step) String() string {
	quoted := make([]string, 0, len(s.Args)+1)
	quoted = append(quoted, "sudo")
	for _, a := range s.Args {
		quoted = append(quoted, shellQuote(a))
	}
	cmd := strings.Join(quoted, " ")
	if s.Stdin != "" {
		cmd += " <<'EOF'\n" + s.Stdin + "EOF"
	}
	return cmd
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote leaves plain words alone and single-quotes anything else for POSIX sh.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// writeFile writes content to path as root, through tee, with mode.
func writeFile(description, path, mode, content string) []Step {
	return []Step{
		{Description: description, Args: []string{"tee", path}, Stdin: content},
		{Description: "", Args: []string{"chmod", mode, path}},
	}
}

// InstallSteps set up and start the CLI's k3s unit, owned by uid owner.
func InstallSteps(k3sPath string, owner int) []Step {
	steps := []Step{
		// Another user may have installed it since up checked: never overwrite their unit.
		{Description: "check " + Unit + " isn't installed yet", Args: []string{"sh", "-c", "[ ! -e " + UnitPath + " ] || { echo '" + Unit + " was installed meanwhile; re-run plural devbox up' >&2; exit 1; }"}},
		{Description: "create " + ConfigDir, Args: []string{"install", "-d", "-m", "0755", ConfigDir}},
		{Description: "create " + StateDir, Args: []string{"install", "-d", "-m", "0700", StateDir}},
	}
	steps = append(steps, writeFile("write the k3s config "+ConfigPath, ConfigPath, "0644", RenderConfig())...)
	steps = append(steps, writeFile("write the systemd unit "+UnitPath+", which runs "+k3sPath+" as root", UnitPath, "0644", RenderUnit(k3sPath, owner))...)
	steps = append(steps, writeFile("persist the gVisor sysctls in "+SysctlPath, SysctlPath, "0644", RenderSysctl())...)
	return append(steps,
		Step{Description: "apply the gVisor sysctls", Args: []string{"sysctl", "-q", "-p", SysctlPath}},
		Step{Description: "reload systemd", Args: []string{"systemctl", "daemon-reload"}},
		Step{Description: "start " + Unit, Args: []string{"systemctl", "enable", "--now", Unit}},
	)
}

// StartSteps restart an installed unit that isn't running.
func StartSteps() []Step {
	return []Step{{Description: "start " + Unit, Args: []string{"systemctl", "enable", "--now", Unit}}}
}

// ReadKubeconfigStep reads the root-owned kubeconfig k3s writes. Root only reads it: the CLI writes the user's copy
// itself (WriteUserFile), so root never creates files in a directory the user controls.
func ReadKubeconfigStep() Step {
	return Step{Description: "read the cluster's kubeconfig " + KubeconfigPath, Args: []string{"cat", KubeconfigPath}}
}

// UnitCgroup is the unit's cgroup (v2, which the host check requires), where KillMode=process leaves its container
// shims. k3s may run them from a data dir other than its own (/var/lib/rancher/k3s/data), so their path doesn't tell.
const UnitCgroup = "/sys/fs/cgroup/system.slice/" + Unit

// ownCleanup stops what KillMode=process leaves running (this cluster's container shims) and unmounts what lives
// under the CLI's own state directory.
const ownCleanup = `set -u
# Every process left in the unit's cgroup (its container shims) and everything under it, killed like k3s-killall.sh
# does: a shim that's only signalled exits and leaves its containers running.
descendants() {
  for pid in "$@"; do
    echo "$pid"
    descendants $(ps -e -o ppid= -o pid= | awk -v p="$pid" '$1 == p {print $2}')
  done
}
shims=$(cat ` + UnitCgroup + `/cgroup.procs 2>/dev/null)
[ -z "$shims" ] || kill -9 $(descendants $shims) 2>/dev/null || true
sleep 2
awk '$2 ~ "^` + StateDir + `(/|$)" {print $2}' /proc/self/mounts | sort -r | xargs -r -n1 umount -l || true
`

// sharedCleanup removes what k3s keeps at fixed paths whatever its data dir (pod mounts under /var/lib/kubelet and
// /run/k3s, Agent Substrate's under /var/lib/ate, the CNI and flannel devices, kube-proxy's iptables rules), like k3s-killall.sh. Another k3s or kubelet
// on the host shares these, so it only runs when there's none.
const sharedCleanup = `set -u
awk '$2 ~ "^(/run/k3s|/var/lib/kubelet/pods|/var/lib/kubelet/plugins|` + SubstrateDir + `)(/|$)" {print $2}' /proc/self/mounts | sort -r | xargs -r -n1 umount -l || true
for link in cni0 flannel.1 flannel-v6.1 flannel-wg flannel-wg-v6; do ip link delete "$link" 2>/dev/null || true; done
for save in iptables-save ip6tables-save; do
  restore="${save%-save}-restore"
  command -v "$save" >/dev/null && "$save" | grep -v -E 'KUBE-|CNI-|FLANNEL|flannel' | "$restore" || true
done
`

// StopSteps stop the unit and everything it left running (KillMode=process keeps containers up), and keep it from
// starting at boot, like k3s-killall.sh: the cluster's data stays, and StartSteps bring it back. With otherCluster
// set, the host-wide cleanup is skipped. Every step tolerates a cluster that's already stopped.
func StopSteps(otherCluster bool) []Step {
	steps := []Step{
		{Description: "stop " + Unit, Args: []string{"sh", "-c", "systemctl disable --now " + Unit + " 2>/dev/null || true"}},
		{Description: "stop the cluster's containers and unmount its volumes", Args: []string{"sh", "-c", ownCleanup}},
	}
	if !otherCluster {
		steps = append(steps, Step{Description: "remove the cluster's network devices, iptables rules and remaining mounts", Args: []string{"sh", "-c", sharedCleanup}})
	}
	return steps
}

// PurgeSteps stop the unit and remove everything the CLI wrote as root, including the cluster's data. With
// otherCluster set (another k3s or kubelet is installed here), the host-wide cleanup is skipped so that cluster
// keeps its mounts, network devices and iptables rules. Every step tolerates a previous, partial purge.
func PurgeSteps(otherCluster bool) []Step {
	data := []string{StateDir}
	if !otherCluster {
		// Another cluster may run Agent Substrate too, and its devboxes' data is there.
		data = append(data, SubstrateDir)
	}
	return append(StopSteps(otherCluster),
		removeData("remove the cluster data", data...),
		// The unit goes last: a purge that stops before this keeps it, so running it again still finds the cluster.
		Step{Description: "remove the unit, config and sysctls", Args: []string{"rm", "-rf", UnitPath, ConfigDir, SysctlPath}},
		Step{Description: "reload systemd", Args: []string{"systemctl", "daemon-reload"}},
	)
}

// removeData deletes dirs, refusing while anything under them is still mounted: rm's --one-file-system only stops at
// mounts of another filesystem, and would descend into a bind mount of the same one (a host path such as /home).
func removeData(description string, dirs ...string) Step {
	script := `set -eu
if awk -v dirs="$*" 'BEGIN { n = split(dirs, d, " ") } { for (i = 1; i <= n; i++) if ($2 == d[i] || index($2, d[i] "/") == 1) found = 1 } END { exit !found }' /proc/self/mounts; then
  echo "still mounted under $*; not deleting it" >&2
  exit 1
fi
rm -rf --one-file-system "$@"
`
	return Step{Description: description, Args: append([]string{"sh", "-c", script, "sh"}, dirs...)}
}

// SharedLeftovers are the commands that finish a purge which spared another cluster: unmount what k3s left at its
// fixed paths and delete Agent Substrate's data. Only right when the other cluster isn't running and doesn't run
// Agent Substrate.
func SharedLeftovers() []Step {
	return []Step{
		{Description: "unmount the pod and Agent Substrate mounts", Args: []string{"sh", "-c", `awk '$2 ~ "^(/run/k3s|/var/lib/kubelet/pods|/var/lib/kubelet/plugins|` + SubstrateDir + `)(/|$)" {print $2}' /proc/self/mounts | sort -r | xargs -r -n1 umount -l`}},
		removeData("delete Agent Substrate's data", SubstrateDir),
	}
}

// OtherClusterInstalled reports whether another k3s, RKE2 or kubelet is installed here, running or not.
func OtherClusterInstalled() bool {
	for _, unit := range []string{"k3s.service", "k3s-agent.service", "rke2-server.service", "rke2-agent.service", "kubelet.service"} {
		for _, dir := range []string{"/etc/systemd/system/", "/lib/systemd/system/", "/usr/lib/systemd/system/"} {
			if fileExists(dir + unit) {
				return true
			}
		}
	}
	return false
}

// UnitInstalled reports whether the CLI's unit exists, on this machine, for any user.
func UnitInstalled() bool {
	_, err := os.Stat(UnitPath)
	return err == nil
}
