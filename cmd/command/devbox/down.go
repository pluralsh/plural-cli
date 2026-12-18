package devbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/common"
	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

func (p *Plural) handleDown(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	release, err := state.Lock()
	if err != nil {
		return err
	}
	defer release()

	st, err := state.Load()
	if err != nil {
		return err
	}
	if st == nil {
		utils.Highlight("No devbox setup on this machine\n")
		return nil
	}
	purge := c.Bool("purge")
	if c.Bool("forget") {
		return forgetExisting(c, st)
	}

	// Checked before Console cleanup, so a refused purge leaves the setup as it was.
	if purge && st.Mode == state.ModeK3s && k3s.UnitInstalled() {
		if err := ownUnit(st); err != nil {
			return err
		}
	}

	// Without --purge, Console removes the cluster through its agent, which a stopped cluster doesn't run.
	if !purge && st.Mode == state.ModeK3s && st.Cluster != nil && k3s.UnitInstalled() && !k3s.Inspect().UnitActive {
		return errors.New("the devbox cluster is stopped, and Console needs it running to remove its services; " +
			"run plural devbox start first, or plural devbox down --purge to delete it")
	}

	// Printing the root steps changes nothing, in Console or on the host.
	if c.Bool("print-root-steps") {
		if purge && st.Mode == state.ModeK3s {
			return k3s.RunAll(k3s.Printer{Out: os.Stdout}, k3s.PurgeSteps(skipSharedCleanup()))
		}
		fmt.Println("# down runs nothing as root without --purge")
		return nil
	}

	if len(st.Runners) > 0 {
		utils.Warn("Suspend or delete this device's devboxes in Console first: removing a runner waits up to 30 minutes for its running devboxes to suspend\n")
	}
	if !c.Bool("yes") {
		msg := "Remove this machine's devbox setup from Console, deleting its devboxes?"
		if purge && st.Mode == state.ModeK3s {
			msg = "Remove this machine's devbox setup from Console and delete its k3s cluster with all devbox data?"
		}
		if !common.Confirm(msg, "PLURAL_DEVBOX_CONFIRM_DOWN") {
			return nil
		}
	}

	if err := p.removeFromConsole(c, st, purge); err != nil {
		return err
	}

	if purge {
		return purgeLocal(c, st)
	}
	if pending := pendingInConsole(st); pending != "" {
		utils.Warn("Not finished: %s; run plural devbox down again later\n", pending)
		return nil
	}
	if st.Mode == state.ModeExisting {
		utils.Success("Removed the Console setup. The existing cluster is still running. Run plural devbox up to register again or plural devbox down --forget to remove local configuration and the CLI-installed operator.\n")
		return nil
	}
	utils.Success("This machine is no longer a devbox device. Its cluster is still running; plural devbox down --purge deletes it, plural devbox up registers it again\n")
	return nil
}

// Recheck under the device lock: the registration may have changed since
// the TUI rendered its confirmation. Forget must never delete a cluster.
func forgetExisting(c *cli.Context, st *state.State) error {
	if c.Bool("purge") || st.Mode != state.ModeExisting || !st.Unregistered() {
		return errors.New("--forget requires an existing cluster after devbox down, without --purge")
	}
	path, err := kubeconfig.Path()
	if err != nil {
		return err
	}
	if st.Kubeconfig != path {
		return errors.New("refusing to remove a kubeconfig outside the saved devbox location")
	}
	if c.Bool("print-root-steps") {
		fmt.Println("# forgetting an existing cluster runs nothing as root")
		return nil
	}
	msg := "Remove local devbox configuration and any operator installed by this CLI? The existing cluster will keep running."
	if !c.Bool("yes") && !common.Confirm(msg, "PLURAL_DEVBOX_CONFIRM_DOWN") {
		return nil
	}
	return purgeLocal(c, st)
}

// removeFromConsole deletes what the state records as created by devbox in Console, saving the state after each
// step so an interrupted down picks up where it stopped.
func (p *Plural) removeFromConsole(c *cli.Context, st *state.State, purge bool) error {
	if st.Project == nil && st.Cluster == nil && len(st.Runners) == 0 {
		return nil
	}
	if err := p.InitConsoleClient(c.String("token"), c.String("url")); err != nil {
		return err
	}
	if p.ConsoleClient.Url() != st.ConsoleURL {
		return fmt.Errorf("this machine is set up with %s, not %s; log in to that Console (or pass --url)", st.ConsoleURL, p.ConsoleClient.Url())
	}
	b := &bootstrap.Bootstrapper{Console: p.ConsoleClient, Out: os.Stdout}
	if err := removeRunners(b, st); err != nil {
		return err
	}
	if st.Cluster != nil {
		ctx, cancel := signalContext()
		defer cancel()
		// A purged k3s cluster is about to vanish: detach it rather than have Console wait on its agent.
		detach := purge && st.Mode == state.ModeK3s
		// Otherwise the agent deletes Agent Substrate from the cluster in one pass, and its SandboxConfigs outlive the
		// controller that clears their finalizer: delete them first. Only while this device's Substrate is recorded:
		// it's cleared once Console starts removing it, and a down after that would wait on a controller that's gone.
		if !detach && st.Cluster.Created && st.Substrate != nil {
			done, err := removeSandboxConfigs(ctx, b, st)
			if err != nil {
				return err
			}
			if !done {
				utils.Warn("The runners or Agent Substrate's SandboxConfigs are still being deleted from the cluster after %s. "+
					"If ate-controller in %s is gone, clear a stuck one's finalizer with: kubectl patch sandboxconfig <name> --type merge -p '{\"metadata\":{\"finalizers\":null}}'\n",
					clusterRemovalWait, bootstrap.SubstrateNamespace)
				return st.Save()
			}
		}
		st.PendingRunners = nil

		// The project and its Agent Substrate are the service catalog's, and stay for the project's other devices.
		st.Substrate = nil
		if err := st.Save(); err != nil {
			return err
		}

		// Without detach, Console has the agent delete the cluster's services first.
		gone, err := b.RemoveCluster(ctx, st.Cluster, detach, clusterRemovalWait)
		if err != nil {
			return err
		}
		if !gone {
			return st.Save()
		}
		st.Cluster = nil
	}
	st.Project = nil
	st.SetupPending = false
	return st.Save()
}

// clusterRemovalWait is how long each of down's waits lasts: for the runners and SandboxConfigs to go, and for
// Console to delete the cluster's services and the cluster.
const clusterRemovalWait = 5 * time.Minute

// removeSandboxConfigs deletes the device's SandboxConfigs once its runners are gone, and reports whether
// everything went within clusterRemovalWait. When this machine can't reach the cluster, it's skipped only once
// Console no longer has the cluster (detached there, as a dead cluster's agent can't remove anything). Otherwise the
// agent may still be running and would delete Agent Substrate's controller before the SandboxConfigs are gone, so down
// stops and keeps the cleanup pending.
func removeSandboxConfigs(ctx context.Context, b *bootstrap.Bootstrapper, st *state.State) (bool, error) {
	kube, dyn, err := clients(st.Kubeconfig)
	if err == nil {
		err = kubeconfig.Verify(ctx, kube, st.KubeSystemUID)
	}
	if err != nil {
		gone, gerr := b.ClusterGone(st.Cluster)
		if gerr != nil {
			return false, gerr
		}
		if !gone {
			return false, fmt.Errorf("can't use the device cluster to delete Agent Substrate's SandboxConfigs: %w. "+
				"If the cluster is gone for good, detach cluster %s in Console, then run plural devbox down again. "+
				"Otherwise fix access through %s and run it again",
				err, st.Cluster.Handle, st.Kubeconfig)
		}
		utils.Warn("Skipped deleting Agent Substrate's SandboxConfigs, as Console no longer has cluster %s: %s\n", st.Cluster.Handle, err)
		return true, nil
	}
	owner, err := b.SubstrateServiceID(st.Cluster)
	if err != nil {
		return false, err
	}
	utils.Highlight("Waiting for the runners, then deleting Agent Substrate's SandboxConfigs while its controller still runs...\n")
	return bootstrap.RemoveSandboxConfigs(ctx, dyn, bootstrap.SandboxCleanup{
		Runners: st.PendingRunners,
		Owner:   owner,
		Verify:  func(ctx context.Context) error { return kubeconfig.Verify(ctx, kube, st.KubeSystemUID) },
	}, clusterRemovalWait)
}

// purgeLocal removes the CLI's k3s cluster, if it made one, and its local files. The state stays while Console still
// has something to remove, so a later down finishes it.
func purgeLocal(c *cli.Context, st *state.State) error {
	// The cluster's agent finishes Console's removal, so it stays until that's done.
	if pending := pendingInConsole(st); pending != "" {
		utils.Warn("Kept this machine's devbox setup: %s; run plural devbox down --purge again to finish\n", pending)
		return nil
	}
	switch st.Mode {
	case state.ModeK3s:
		// Decided once, before the purge removes the unit it looks for.
		skip := skipSharedCleanup()
		spared := skip && k3s.UnitInstalled()
		if err := rootRunner(c, k3s.PurgeSteps(skip)); err != nil {
			return err
		}
		utils.Success("Deleted the k3s cluster\n")
		if spared {
			utils.Warn("Another Kubernetes cluster is installed or serving on this machine, so the pod mounts under /var/lib/kubelet and /run/k3s, and Agent Substrate's data in %s, were left for it. "+
				"If it isn't running and doesn't run Agent Substrate, remove them with:\n", k3s.SubstrateDir)
			_ = k3s.RunAll(k3s.Printer{Out: os.Stdout}, k3s.SharedLeftovers())
		}
	case state.ModeExisting:
		// Console only drains the cluster's services; the operator this setup installed stays unless removed here.
		if st.AgentInstalled {
			if err := uninstallAgent(st); err != nil {
				return fmt.Errorf("removing the deployment operator this setup installed: %w", err)
			}
			utils.Success("Removed the deployment operator\n")
		}
		utils.Highlight("Left the existing cluster running; it was never created by this CLI\n")
	}
	if err := removeLocalFiles(st); err != nil {
		return err
	}
	utils.Success("This machine's devbox setup is removed\n")
	return nil
}

// removeRunners removes the device's runners from Console and records them as pending, so down waits for their
// DevboxRunners before deleting Agent Substrate's SandboxConfigs.
func removeRunners(b *bootstrap.Bootstrapper, st *state.State) error {
	// Kept until the SandboxConfigs are dealt with, so a down that stops before then still waits for them.
	for _, r := range st.Runners {
		if !slices.Contains(st.PendingRunners, r.Name) {
			st.PendingRunners = append(st.PendingRunners, r.Name)
		}
	}
	if err := st.Save(); err != nil {
		return err
	}
	// The project's runner global service deploys the default runner while the cluster has its tag: untagging has
	// Console drain it. Done for every registration this setup made, also one an interrupted up didn't record the
	// runner for.
	if st.Cluster != nil && st.Cluster.Created {
		untagged, err := b.DetachRunner(st.Cluster)
		if err != nil {
			return err
		}
		if untagged && !slices.Contains(st.PendingRunners, bootstrap.DefaultRunnerName) {
			st.PendingRunners = append(st.PendingRunners, bootstrap.DefaultRunnerName)
			if err := st.Save(); err != nil {
				return err
			}
		}
	}
	// Over a copy: RemoveRunner compacts st.Runners in place. The catalog's runner has no service of the CLI's, so
	// this deletes only the services runner add created.
	for _, r := range append([]state.Runner(nil), st.Runners...) {
		if err := b.RemoveRunner(r); err != nil {
			return err
		}
		st.RemoveRunner(r.Name)
		if err := st.Save(); err != nil {
			return err
		}
	}
	return nil
}

// skipSharedCleanup reports whether the purge must leave host-wide network state alone: another k3s, RKE2 or kubelet
// is installed or running here and uses it too, or the CLI's own unit was never installed (a first run that stopped
// before its root steps), so none of that state is this cluster's.
func skipSharedCleanup() bool {
	return !k3s.UnitInstalled() || k3s.OtherClusterInstalled() || k3s.Inspect().OtherServer != ""
}

// uninstallAgent removes the deployment operator from the device cluster, after checking it's still that cluster.
func uninstallAgent(st *state.State) error {
	kube, _, err := clients(st.Kubeconfig)
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	if err := kubeconfig.Verify(ctx, kube, st.KubeSystemUID); err != nil {
		return err
	}
	if err := kubeconfig.Use(st.Kubeconfig); err != nil {
		return err
	}
	return console.UninstallAgent(console.OperatorNamespace)
}

// pendingInConsole says what down still has to remove from Console, if anything.
func pendingInConsole(st *state.State) string {
	if st.Cluster != nil {
		return "Console is still removing cluster " + st.Cluster.Handle
	}
	return ""
}

func removeLocalFiles(st *state.State) error {
	if st.Kubeconfig != "" {
		if err := os.Remove(st.Kubeconfig); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	path, err := state.Path()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
