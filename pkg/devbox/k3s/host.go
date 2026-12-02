package k3s

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Host is what the unit needs from the machine, read before anything runs as root.
type Host struct {
	// Systemd is set when systemd is PID 1 (WSL has it off by default).
	Systemd bool
	// CgroupV2 is set on the unified hierarchy; Kubernetes 1.37's kubelet refuses cgroup v1 by default.
	CgroupV2 bool
	// UnitActive is set when the CLI's own unit is running.
	UnitActive bool
	// OtherServer names another Kubernetes server already running here, if any.
	OtherServer string
	// BadMounts are /proc/mounts lines the kubelet can't parse (it expects 6 fields and refuses to start otherwise).
	BadMounts []string
}

// Inspect reads the host.
func Inspect() Host {
	h := Host{
		Systemd:  pid1IsSystemd(),
		CgroupV2: fileExists("/sys/fs/cgroup/cgroup.controllers"),
	}
	if mounts, err := os.ReadFile("/proc/mounts"); err == nil {
		h.BadMounts = UnparseableMounts(string(mounts))
	}
	if h.Systemd {
		h.UnitActive = unitActive(Unit)
		for _, other := range []string{"k3s.service", "k3s-agent.service", "rke2-server.service", "rke2-agent.service", "kubelet.service"} {
			if unitActive(other) {
				h.OtherServer = other
				break
			}
		}
	}
	if h.OtherServer == "" && !h.UnitActive && portOpen("127.0.0.1:6443") {
		h.OtherServer = "a Kubernetes API server on 127.0.0.1:6443"
	}
	return h
}

// Problems lists why the CLI can't run its unit here, each with a fix.
func (h Host) Problems() []string {
	var out []string
	if !h.Systemd {
		out = append(out, "systemd isn't running as PID 1, and the devbox cluster runs as a systemd unit. "+
			"On WSL, add \"[boot]\\nsystemd=true\" to /etc/wsl.conf and run `wsl --shutdown` from Windows.")
	}
	if !h.CgroupV2 {
		out = append(out, "the host uses cgroup v1, which Kubernetes 1.37's kubelet refuses. Boot with the unified hierarchy "+
			"(systemd.unified_cgroup_hierarchy=1 on the kernel command line; on JetPack, use JetPack 6 or newer).")
	}
	if h.OtherServer != "" {
		out = append(out, fmt.Sprintf("%s is already running, and two clusters can't share this host's ports and network setup. "+
			"Stop it, or use it with `plural devbox up --existing-cluster --context <context>`.", h.OtherServer))
	}
	for _, m := range h.BadMounts {
		fix := "unmount it"
		if strings.HasPrefix(m, "/Docker/host") {
			// Docker Desktop's WSL integration mounts its resources with "Program Files" unescaped in the options.
			fix = "it's Docker Desktop's WSL integration; run `sudo umount /Docker/host` (Docker Desktop mounts it again when it restarts)"
		}
		out = append(out, fmt.Sprintf("the mount at %s has spaces in its options, so the kubelet can't parse /proc/mounts and won't start: %s.", m, fix))
	}
	return out
}

// UnparseableMounts returns the mount points of /proc/mounts lines that don't have the 6 fields the kubelet expects.
func UnparseableMounts(mounts string) []string {
	var out []string
	for _, line := range strings.Split(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || len(fields) == 6 {
			continue
		}
		mountPoint := line
		if len(fields) > 1 {
			mountPoint = fields[1]
		}
		out = append(out, mountPoint)
	}
	return out
}

// ShimsRunning reports whether containerd shims from the unit's k3s still run, as after a stop interrupted before
// it killed them: the unit's KillMode=process leaves them, and their containers, running.
func ShimsRunning() bool {
	procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range procs {
		cmdline, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if isShim(strings.SplitN(string(cmdline), "\x00", 2)[0]) {
			return true
		}
	}
	return false
}

func isShim(exe string) bool {
	rest, ok := strings.CutPrefix(exe, DataDir+"/data/")
	if !ok {
		return false
	}
	_, bin, ok := strings.Cut(rest, "/")
	return ok && strings.HasPrefix(bin, "bin/containerd-shim")
}

func pid1IsSystemd() bool {
	comm, err := os.ReadFile("/proc/1/comm")
	return err == nil && strings.TrimSpace(string(comm)) == "systemd"
}

// unitActive counts a unit systemd is (re)starting as running: a crash-looping server still holds the host's ports
// between restarts.
func unitActive(unit string) bool {
	out, _ := exec.Command("systemctl", "is-active", unit).Output()
	switch strings.TrimSpace(string(out)) {
	case "active", "activating", "reloading", "deactivating":
		return true
	}
	return false
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func portOpen(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Runner runs root steps. Sudo is the real one; tests and --print-root-steps use others.
type Runner interface {
	Run(step Step) error
}

// Sudo runs each step with sudo, prompting on the terminal when sudo needs a password.
type Sudo struct {
	Out io.Writer
}

// Output runs a step with sudo and returns what it printed, for reading root-owned files.
func (s Sudo) Output(step Step) ([]byte, error) {
	cmd := exec.Command("sudo", step.Args...)
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", strings.Join(append([]string{"sudo"}, step.Args...), " "), err)
	}
	return out, nil
}

// WriteUserFile writes data to path as the invoking user, readable by them only. It writes a fresh temp file
// (O_EXCL) next to path and renames it into place, so a symlink planted at path is replaced, never followed, and it
// refuses a symlinked parent directory.
func WriteUserFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil {
		return err
	} else if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to write the cluster's kubeconfig through it", dir)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s Sudo) Run(step Step) error {
	cmd := exec.Command("sudo", step.Args...)
	if step.Stdin != "" {
		cmd.Stdin = strings.NewReader(step.Stdin)
	} else {
		cmd.Stdin = os.Stdin
	}
	// tee echoes what it writes; the step's description says what it is instead.
	if len(step.Args) > 0 && step.Args[0] == "tee" {
		cmd.Stdout = io.Discard
	} else {
		cmd.Stdout = s.Out
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(append([]string{"sudo"}, step.Args...), " "), err)
	}
	return nil
}

// Printer writes the steps instead of running them, for --print-root-steps.
type Printer struct {
	Out io.Writer
}

func (p Printer) Run(step Step) error {
	if step.Description != "" {
		fmt.Fprintf(p.Out, "# %s\n", step.Description)
	}
	fmt.Fprintln(p.Out, step.String())
	return nil
}

// RunAll runs steps in order, stopping at the first failure.
func RunAll(r Runner, steps []Step) error {
	for _, s := range steps {
		if err := r.Run(s); err != nil {
			return err
		}
	}
	return nil
}
