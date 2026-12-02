package k3s_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
)

func TestParseVersion(t *testing.T) {
	v, err := k3s.ParseVersion("k3s version v1.37.2+k3s1 (079ffa8d)\ngo version go1.26.1\n")
	require.NoError(t, err)
	assert.Equal(t, "v1.37.2+k3s1", v)

	_, err = k3s.ParseVersion("command not found")
	assert.Error(t, err)
}

func TestSupported(t *testing.T) {
	for version, want := range map[string]bool{
		"v1.37.0+k3s1":     true,
		"v1.37.2+k3s1":     true,
		"v1.38.0-rc1+k3s1": true,
		"v1.36.9+k3s1":     false,
		"v1.32.3+k3s1":     false,
	} {
		got, err := k3s.Supported(version)
		require.NoError(t, err, version)
		assert.Equal(t, want, got, version)
	}
	_, err := k3s.Supported("latest")
	assert.Error(t, err)
}

func TestRenderConfig(t *testing.T) {
	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(k3s.RenderConfig()), &cfg))
	assert.Equal(t, k3s.DataDir, cfg["data-dir"])
	assert.Equal(t, k3s.KubeconfigPath, cfg["write-kubeconfig"])
	assert.Equal(t, "0600", cfg["write-kubeconfig-mode"])
	assert.Equal(t, []any{"traefik", "servicelb"}, cfg["disable"])
	assert.Equal(t, "host-gw", cfg["flannel-backend"])
}

func TestRenderUnit(t *testing.T) {
	unit := k3s.RenderUnit("/usr/local/bin/k3s", 1000)
	assert.Contains(t, unit, "\n# Owner: uid 1000\n")
	assert.Contains(t, unit, "ExecStart=/usr/local/bin/k3s server --config "+k3s.ConfigPath+"\n")
	assert.Contains(t, unit, "Type=notify")
	assert.Contains(t, unit, "Delegate=yes")
	// atelet's bidirectional mount of /var/lib/ate needs a shared /, which WSL doesn't give by default.
	assert.Contains(t, unit, "ExecStartPre=-/bin/mount --make-rshared /\n")
}

func TestInstallSteps(t *testing.T) {
	steps := k3s.InstallSteps("/usr/local/bin/k3s", 1000)

	var written []string
	for _, s := range steps {
		assert.NotEqual(t, "curl", s.Args[0], "the CLI never downloads k3s")
		if s.Args[0] == "tee" {
			written = append(written, s.Args[1])
		}
	}
	assert.Equal(t, []string{k3s.ConfigPath, k3s.UnitPath, k3s.SysctlPath}, written)
	assert.Equal(t, []string{"systemctl", "enable", "--now", k3s.Unit}, steps[len(steps)-1].Args)
}

func TestReadKubeconfigStepOnlyReads(t *testing.T) {
	assert.Equal(t, []string{"cat", k3s.KubeconfigPath}, k3s.ReadKubeconfigStep().Args)
}

func TestWriteUserFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".plural", "devbox-kubeconfig")
	require.NoError(t, k3s.WriteUserFile(path, []byte("one")))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// A symlink planted at the path is replaced, not written through.
	target := filepath.Join(dir, "elsewhere")
	require.NoError(t, os.WriteFile(target, []byte("untouched"), 0o644))
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink(target, path))
	require.NoError(t, k3s.WriteUserFile(path, []byte("two")))
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "untouched", string(data))
	info, err = os.Lstat(path)
	require.NoError(t, err)
	assert.Zero(t, info.Mode()&os.ModeSymlink)

	// A symlinked parent directory is refused.
	linked := filepath.Join(dir, "linked")
	require.NoError(t, os.Symlink(t.TempDir(), linked))
	assert.ErrorContains(t, k3s.WriteUserFile(filepath.Join(linked, "kubeconfig"), []byte("x")), "symlink")
}

// removedBy returns what a step deletes: an rm's operands, or the directories a guarded data removal gets.
func removedBy(t *testing.T, s k3s.Step) []string {
	switch {
	case s.Args[0] == "rm":
		assert.Equal(t, []string{"rm", "-rf"}, s.Args[:2])
		return s.Args[2:]
	case s.Args[0] == "sh" && len(s.Args) > 4:
		assert.Contains(t, s.Args[2], "rm -rf --one-file-system")
		return s.Args[4:]
	}
	return nil
}

func TestPurgeStepsOnlyRemoveTheCLIsFiles(t *testing.T) {
	for _, other := range []bool{false, true} {
		steps := k3s.PurgeSteps(other)
		removed := make([]string, 0, 5)
		for _, s := range steps {
			removed = append(removed, removedBy(t, s)...)
			// Never another install's paths.
			joined := strings.Join(s.Args, " ")
			assert.NotContains(t, joined, "/var/lib/rancher")
			assert.NotContains(t, joined, "/etc/rancher")
		}
		want := []string{k3s.UnitPath, k3s.ConfigDir, k3s.SysctlPath, k3s.StateDir}
		if !other {
			// Agent Substrate's data goes too, unless another cluster may be using it.
			want = append(want, k3s.SubstrateDir)
		}
		assert.ElementsMatch(t, want, removed)

		// The unit goes after the data, so a purge that stops part-way still finds the cluster when run again.
		unit, data := -1, -1
		for i, s := range steps {
			for _, r := range removedBy(t, s) {
				switch r {
				case k3s.UnitPath:
					unit = i
				case k3s.StateDir:
					data = i
				}
			}
		}
		assert.Less(t, data, unit)
	}
}

// TestPurgeRefusesMountedData runs the data removal with a stand-in rm: a directory with a mount under it is never
// handed to rm, since --one-file-system wouldn't stop at a bind mount of the same filesystem.
func TestPurgeRefusesMountedData(t *testing.T) {
	var step k3s.Step
	for _, s := range k3s.PurgeSteps(false) {
		if s.Args[0] == "sh" && len(s.Args) > 4 {
			step = s
		}
	}
	require.NotEmpty(t, step.Args)

	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "rm.log")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "rm"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755))
	run := func(dirs ...string) error {
		cmd := exec.Command("sh", append([]string{"-c", step.Args[2], "sh"}, dirs...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		return cmd.Run()
	}

	// /proc is a mount point, and /sys has mounts under it.
	for _, dir := range []string{"/proc", "/sys"} {
		assert.Error(t, run(t.TempDir(), dir))
		_, err := os.Stat(log)
		assert.True(t, os.IsNotExist(err), "rm ran for %s", dir)
	}

	free := t.TempDir()
	require.NoError(t, run(free, free+"-other"))
	got, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "-rf --one-file-system "+free+" "+free+"-other\n", string(got))
}

func TestStopStepsScriptsParse(t *testing.T) {
	for _, s := range k3s.StopSteps(false) {
		if s.Args[0] == "sh" {
			out, err := exec.Command("sh", "-n", "-c", s.Args[2]).CombinedOutput()
			assert.NoError(t, err, string(out))
		}
	}
	// Containers outlive a shim that's only signalled: stop kills each shim's whole process tree.
	assert.Contains(t, k3s.StopSteps(false)[1].Args[2], "kill -9 $(descendants $shims)")
}

func TestStopStepsKeepTheData(t *testing.T) {
	for _, other := range []bool{false, true} {
		for _, s := range k3s.StopSteps(other) {
			assert.NotEqual(t, "rm", s.Args[0], "stop keeps the cluster's files")
		}
	}
	assert.Contains(t, k3s.StopSteps(false)[0].Args[2], "systemctl disable --now "+k3s.Unit)
}

func TestPurgeStepsSpareAnotherCluster(t *testing.T) {
	joined := func(steps []k3s.Step) string {
		var b strings.Builder
		for _, s := range steps {
			b.WriteString(strings.Join(s.Args, " ") + "\n")
		}
		return b.String()
	}
	alone := joined(k3s.PurgeSteps(false))
	assert.Contains(t, alone, "iptables-save")
	assert.Contains(t, alone, "/var/lib/kubelet/pods")

	shared := joined(k3s.PurgeSteps(true))
	assert.NotContains(t, shared, "iptables")
	assert.NotContains(t, shared, "ip link delete")
	assert.NotContains(t, shared, "/var/lib/kubelet")
	assert.NotContains(t, shared, "/run/k3s")
	assert.NotContains(t, shared, k3s.SubstrateDir)
	// The unit stop tolerates a previous, partial purge.
	assert.Contains(t, shared, "|| true")
}

func TestPrinter(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, k3s.RunAll(k3s.Printer{Out: &out}, k3s.InstallSteps("/usr/local/bin/k3s", 1000)))
	assert.Contains(t, out.String(), "# write the systemd unit "+k3s.UnitPath+", which runs /usr/local/bin/k3s as root\nsudo tee "+k3s.UnitPath+" <<'EOF'\n")
	assert.Contains(t, out.String(), "sudo systemctl enable --now "+k3s.Unit)
}

func TestHostProblems(t *testing.T) {
	assert.Empty(t, k3s.Host{Systemd: true, CgroupV2: true}.Problems())

	problems := k3s.Host{Systemd: false, CgroupV2: false, OtherServer: "k3s.service"}.Problems()
	require.Len(t, problems, 3)
	assert.Contains(t, problems[0], "/etc/wsl.conf")
	assert.Contains(t, problems[1], "cgroup v1")
	assert.Contains(t, problems[2], "--existing-cluster")
}

func TestUnparseableMounts(t *testing.T) {
	mounts := "proc /proc proc rw,nosuid 0 0\n" +
		`C:\134Program\040Files\134Docker /Docker/host 9p rw,aname=drvfs;path=C:\Program Files\Docker;symlinkroot=/mnt/ 0 0` + "\n" +
		"tmpfs /run tmpfs rw 0 0\n"
	assert.Equal(t, []string{"/Docker/host"}, k3s.UnparseableMounts(mounts))
	assert.Empty(t, k3s.UnparseableMounts("proc /proc proc rw 0 0\n\n"))

	problems := k3s.Host{Systemd: true, CgroupV2: true, BadMounts: []string{"/Docker/host"}}.Problems()
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0], "sudo umount /Docker/host")
}

func TestStepStringQuotesForTheShell(t *testing.T) {
	plain := k3s.Step{Args: []string{"systemctl", "enable", "--now", k3s.Unit}}
	assert.Equal(t, "sudo systemctl enable --now "+k3s.Unit, plain.String())

	// A printed sh -c step must hand the whole script to sh as one argument when pasted.
	for _, step := range k3s.PurgeSteps(false) {
		if step.Args[0] != "sh" {
			continue
		}
		out, err := exec.Command("sh", "-c", "set -- "+strings.TrimPrefix(step.String(), "sudo ")+`; printf '%s\n' "$#"; printf '%s' "$3"`).Output()
		require.NoError(t, err)
		count, script, _ := strings.Cut(string(out), "\n")
		assert.Equal(t, strconv.Itoa(len(step.Args)), count)
		assert.Equal(t, step.Args[2], script)
	}

	quoted := k3s.Step{Args: []string{"echo", "it's"}}
	assert.Equal(t, `sudo echo 'it'\''s'`, quoted.String())
}

func TestInstallGuidance(t *testing.T) {
	assert.Contains(t, k3s.InstallGuidance(""), "isn't installed")
	g := k3s.InstallGuidance("v1.32.3+k3s1")
	assert.Contains(t, g, "k3s v1.32.3+k3s1 is installed")
	assert.Contains(t, g, "INSTALL_K3S_VERSION="+k3s.PinnedVersion)
	assert.Contains(t, g, "INSTALL_K3S_SKIP_START=true")
}

func TestSharedLeftovers(t *testing.T) {
	steps := k3s.SharedLeftovers()
	require.Len(t, steps, 2)
	out, err := exec.Command("sh", "-n", "-c", steps[0].Args[2]).CombinedOutput()
	assert.NoError(t, err, string(out))
	assert.Contains(t, steps[0].Args[2], k3s.SubstrateDir)
	assert.Equal(t, []string{k3s.SubstrateDir}, removedBy(t, steps[1]))
}
