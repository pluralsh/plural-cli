package devbox

import (
	"errors"
	"fmt"
	"os"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/common"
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

	// Printing the root steps changes nothing, in Console or on the host.
	if c.Bool("print-root-steps") {
		if purge && st.Mode == state.ModeK3s {
			return k3s.RunAll(k3s.Printer{Out: os.Stdout}, k3s.PurgeSteps(skipSharedCleanup()))
		}
		fmt.Println("# down runs nothing as root without --purge")
		return nil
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

	// The marker this setup wrote, recorded apart from the registration so a down interrupted after Console
	// cleanup can still clear it. States from before that record fall back to the registration.
	registered := firstOf(st.Marker, clusterHandleOf(st))
	if err := p.removeFromConsole(c, st, purge); err != nil {
		return err
	}

	// The cluster stays unless purged, so a later up reuses it; drop the marker so that up isn't refused.
	if !purge || st.Mode == state.ModeExisting {
		if err := clearMarker(st, registered); err != nil {
			utils.Warn("Couldn't remove the kube-system/plural-devbox marker: %v; plural devbox down retries it\n", err)
		} else if st.Marker != "" {
			st.Marker = ""
			if err := st.Save(); err != nil {
				return err
			}
		}
	}

	if purge {
		return purgeLocal(c, st)
	}
	utils.Success("This machine is no longer a devbox device. Its cluster is still running; plural devbox down --purge deletes it, plural devbox up registers it again\n")
	return nil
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
	// Over a copy: RemoveRunner compacts st.Runners in place.
	for _, r := range append([]state.Runner(nil), st.Runners...) {
		if err := b.RemoveRunner(r); err != nil {
			return err
		}
		st.RemoveRunner(r.Name)
		if err := st.Save(); err != nil {
			return err
		}
	}
	if st.Cluster != nil {
		if err := b.RemoveSubstrateIfLast(st.Project, st.Substrate, st.Cluster.ID); err != nil {
			return err
		}
		st.Substrate = nil
		// A purged cluster is about to vanish: detach it rather than have Console wait on its agent.
		if err := b.RemoveCluster(st.Cluster, purge && st.Mode != state.ModeExisting); err != nil {
			return err
		}
		st.Cluster = nil
	}
	if b.RemoveProjectIfCreated(st.Project) {
		st.Project = nil
	}
	return st.Save()
}

// purgeLocal removes the CLI's k3s cluster, if it made one, and its local files.
func purgeLocal(c *cli.Context, st *state.State) error {
	switch st.Mode {
	case state.ModeK3s:
		if err := rootRunner(c, k3s.PurgeSteps(skipSharedCleanup())); err != nil {
			return err
		}
		utils.Success("Deleted the k3s cluster\n")
	case state.ModeExisting:
		utils.Highlight("Left the existing cluster running; it was never created by this CLI\n")
	}
	if err := removeLocalFiles(st); err != nil {
		return err
	}
	utils.Success("This machine's devbox setup is removed\n")
	return nil
}

// skipSharedCleanup reports whether the purge must leave host-wide network state alone: another k3s, RKE2 or kubelet
// is installed or running here and uses it too, or the CLI's own unit was never installed (a first run that stopped
// before its root steps), so none of that state is this cluster's.
func skipSharedCleanup() bool {
	return !k3s.UnitInstalled() || k3s.OtherClusterInstalled() || k3s.Inspect().OtherServer != ""
}

// clearMarker deletes the cluster's kube-system/plural-devbox marker when it's this setup's: the one written for the
// registration this machine made (handle) on its Console. A setup that never registered, or was refused because the
// cluster is another setup's, leaves that marker alone.
func clearMarker(st *state.State, handle string) error {
	if st.Kubeconfig == "" || st.KubeSystemUID == "" || handle == "" {
		return nil
	}
	kube, _, err := clients(st.Kubeconfig)
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	if err := kubeconfig.Verify(ctx, kube, st.KubeSystemUID); err != nil {
		return err
	}
	b := &bootstrap.Bootstrapper{Kube: kube}
	marker, err := b.ReadMarker(ctx)
	if err != nil || !ownsMarker(marker, st.ConsoleURL, handle) {
		return err
	}
	return b.DeleteMarker(ctx)
}

// ownsMarker reports whether the marker was written for this machine's registration.
func ownsMarker(m *bootstrap.Marker, consoleURL, handle string) bool {
	return m != nil && handle != "" && m.ConsoleURL == consoleURL && m.Cluster == handle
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
