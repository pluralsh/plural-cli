package devbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/common"
	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

// errPrinted stops a command after --print-root-steps printed what it would run.
var errPrinted = errors.New("printed the root steps")

// refuseRoot keeps the state file in the invoking user's home: the CLI asks sudo for the few steps that need root.
func refuseRoot() error {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		return errors.New("run plural devbox as your own user, not root; it uses sudo for the steps that need root")
	}
	return nil
}

// rootRunner runs, or with --print-root-steps prints, steps that need root, after confirming them unless --yes.
func rootRunner(c *cli.Context, steps []k3s.Step) error {
	return rootRunnerThen(c, steps, nil)
}

// rootRunnerThen is rootRunner with confirmed, which runs after the user agreed and before the first step.
func rootRunnerThen(c *cli.Context, steps []k3s.Step, confirmed func() error) error {
	if c.Bool("print-root-steps") {
		if err := k3s.RunAll(k3s.Printer{Out: os.Stdout}, steps); err != nil {
			return err
		}
		return errPrinted
	}
	if !c.Bool("yes") {
		fmt.Println("These steps need root and run with sudo:")
		for _, s := range steps {
			if s.Description != "" {
				fmt.Printf("  - %s\n", s.Description)
			}
		}
		if !common.Confirm("Run them?", "PLURAL_DEVBOX_CONFIRM_ROOT") {
			return errors.New("cancelled; re-run with --print-root-steps to see the exact commands")
		}
	}
	if confirmed != nil {
		if err := confirmed(); err != nil {
			return err
		}
	}
	return k3s.RunAll(k3s.Sudo{Out: os.Stdout}, steps)
}

// ensureCluster brings up or adopts the device cluster and records it in st. It returns with KUBECONFIG set to
// the device's kubeconfig only.
func ensureCluster(ctx context.Context, c *cli.Context, st *state.State) error {
	path, err := kubeconfig.Path()
	if err != nil {
		return err
	}
	if c.Bool("existing-cluster") && st.Mode != "" && st.Mode != state.ModeExisting {
		return fmt.Errorf("this machine already has a %s devbox cluster; run plural devbox down --purge before using --existing-cluster", st.Mode)
	}

	switch {
	case st.Mode == state.ModeExisting:
		// Pinned on the first up; nothing to start.
	case c.Bool("existing-cluster"):
		if err := kubeconfig.Pin(c.String("kubeconfig"), c.String("context"), path); err != nil {
			return err
		}
		st.Mode, st.Kubeconfig = state.ModeExisting, path
	case runtime.GOOS == "linux":
		if err := ensureK3s(ctx, c, st, path); err != nil {
			return err
		}
	case runtime.GOOS == "darwin":
		return errors.New("k3s doesn't run on macOS directly: run it in a Lima VM (for example `limactl start template://k3s`, " +
			"with Kubernetes 1.37 or newer), then run plural devbox up --existing-cluster --kubeconfig <the VM's kubeconfig>")
	default:
		return fmt.Errorf("plural devbox up runs on Linux and macOS, not %s", runtime.GOOS)
	}

	return kubeconfig.Use(st.Kubeconfig)
}

// ensureK3s starts the CLI's own k3s unit, or reuses it on a re-run.
func ensureK3s(ctx context.Context, c *cli.Context, st *state.State, userKubeconfig string) error {
	host := k3s.Inspect()
	installed := k3s.UnitInstalled()
	if installed {
		if err := ownUnit(st); err != nil {
			return err
		}
	}

	if !installed || !host.UnitActive {
		// Only checked before starting: a running unit of ours makes the other checks moot.
		if problems := host.Problems(); len(problems) > 0 {
			return fmt.Errorf("this machine can't run the devbox cluster yet:\n  - %s", strings.Join(problems, "\n  - "))
		}
	}

	var steps []k3s.Step
	version := ""
	switch {
	case installed && host.UnitActive:
		utils.Highlight("Using the running %s\n", k3s.Unit)
	case installed:
		steps = k3s.StartSteps()
	default:
		bin, err := supportedK3s()
		if err != nil {
			return err
		}
		utils.Highlight("Starting a k3s %s cluster for devboxes as %s\n", bin.Version, k3s.Unit)
		steps, version = k3s.InstallSteps(bin.Path, os.Getuid()), bin.Version
	}

	// A cluster this run (re)starts must report Ready again, not by the condition stored before it stopped.
	var startedAt time.Time
	if len(steps) > 0 {
		startedAt = time.Now()
		// Once the user agreed, record the cluster (and where its kubeconfig goes) before changing the host, so a run
		// that fails or stops part-way can still be cleaned up with down --purge (its steps tolerate what wasn't
		// created). A cancelled prompt records nothing.
		record := func() error {
			st.Mode, st.Kubeconfig = state.ModeK3s, userKubeconfig
			if st.K3s == nil {
				st.K3s = &state.K3s{Unit: k3s.Unit, ConfigPath: k3s.ConfigPath, DataDir: k3s.DataDir}
			}
			return st.Save()
		}
		if err := rootRunnerThen(c, steps, record); err != nil {
			return err
		}
	}

	// k3s writes its kubeconfig once the API server is up.
	if err := waitForFile(ctx, k3s.KubeconfigPath, 3*time.Minute); err != nil {
		return fmt.Errorf("k3s didn't write %s; check `journalctl -u %s`: %w", k3s.KubeconfigPath, k3s.Unit, err)
	}
	if _, err := os.Stat(userKubeconfig); err != nil || len(steps) > 0 {
		read := k3s.ReadKubeconfigStep()
		if c.Bool("print-root-steps") {
			_ = k3s.Printer{Out: os.Stdout}.Run(read)
			return errPrinted
		}
		// Root only reads the kubeconfig; the user's copy is written by this process, as the user.
		data, err := k3s.Sudo{}.Output(read)
		if err != nil {
			return err
		}
		if err := k3s.WriteUserFile(userKubeconfig, data); err != nil {
			return err
		}
	}

	st.Mode, st.Kubeconfig = state.ModeK3s, userKubeconfig
	if st.K3s == nil {
		st.K3s = &state.K3s{Unit: k3s.Unit, ConfigPath: k3s.ConfigPath, DataDir: k3s.DataDir}
	}
	if version != "" {
		st.K3s.Version = version
	}

	client, _, err := clients(userKubeconfig)
	if err != nil {
		return err
	}
	utils.Highlight("Waiting for the node to become ready...\n")
	return bootstrap.WaitNodeReady(ctx, client, startedAt, 5*time.Minute)
}

// ownUnit refuses the installed k3s unit when it's another user's devbox cluster: the unit is machine-wide, and using
// or purging it would take over or delete that user's setup. A unit without an owner line counts as this user's only
// when their state recorded starting it.
func ownUnit(st *state.State) error {
	uid, ok := k3s.UnitOwner()
	switch {
	case ok && uid == os.Getuid():
		return nil
	case ok:
		return fmt.Errorf("%s runs another user's devbox cluster (uid %d); one machine runs one, so set this machine up from that user, "+
			"or have them run plural devbox down --purge first", k3s.Unit, uid)
	case st.K3s != nil:
		return nil
	default:
		return fmt.Errorf("%s is installed, but this user's devbox state doesn't record it. Have whoever set it up run plural devbox down --purge; "+
			"if it's yours and ~/.plural/devbox.yml is lost, remove it with `sudo systemctl disable --now %s && sudo rm -rf --one-file-system %s %s %s %s`",
			k3s.Unit, k3s.Unit, k3s.UnitPath, k3s.ConfigDir, k3s.SysctlPath, k3s.StateDir)
	}
}

// supportedK3s finds a k3s binary root may run and that's new enough, or says how to get one.
func supportedK3s() (*k3s.Binary, error) {
	bin, err := k3s.FindBinary()
	if errors.Is(err, k3s.ErrNotInstalled) {
		return nil, errors.New(k3s.InstallGuidance(""))
	}
	if err != nil {
		return nil, err
	}
	ok, err := k3s.Supported(bin.Version)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New(k3s.InstallGuidance(bin.Version))
	}
	return bin, nil
}

func waitForFile(ctx context.Context, path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
