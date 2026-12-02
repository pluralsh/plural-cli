package devbox

import (
	"errors"
	"strings"
	"time"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

// localCluster loads a setup whose k3s cluster this user runs, which stop and start manage.
func localCluster() (*state.State, error) {
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	switch {
	case st == nil || st.Mode == "":
		return nil, errors.New("this machine isn't a devbox device yet; run plural devbox up first")
	case st.Mode != state.ModeK3s:
		return nil, errors.New("this device uses an existing cluster, which plural devbox doesn't run; stop and start it the way you run it")
	case !k3s.UnitInstalled():
		return nil, errors.New("the devbox cluster isn't installed; run plural devbox up")
	}
	return st, ownUnit(st)
}

func (p *Plural) handleStop(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	release, err := state.Lock()
	if err != nil {
		return err
	}
	defer release()
	if _, err := localCluster(); err != nil {
		return err
	}
	// The steps are safe to repeat, so an interrupted stop that left containers behind finishes here.
	active := k3s.Inspect().UnitActive
	if !active && !k3s.ShimsRunning() {
		utils.Success("The devbox cluster is already stopped\n")
		return nil
	}
	if active {
		utils.Warn("Running devboxes stop without suspending; suspend the ones you're using in Console first.\n")
	}
	if err := rootRunner(c, k3s.StopSteps(skipSharedCleanup())); err != nil {
		if errors.Is(err, errPrinted) {
			return nil
		}
		return err
	}
	utils.Success("Stopped the devbox cluster; it stays off after a reboot until plural devbox start\n")
	return nil
}

func (p *Plural) handleStart(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	release, err := state.Lock()
	if err != nil {
		return err
	}
	defer release()
	st, err := localCluster()
	if err != nil {
		return err
	}
	if host := k3s.Inspect(); host.UnitActive {
		utils.Success("The devbox cluster is already running\n")
		return nil
	} else if problems := host.Problems(); len(problems) > 0 {
		return errors.New("this machine can't run the devbox cluster right now:\n  - " + strings.Join(problems, "\n  - "))
	}
	startedAt := time.Now()
	if err := rootRunner(c, k3s.StartSteps()); err != nil {
		if errors.Is(err, errPrinted) {
			return nil
		}
		return err
	}
	kube, _, err := clients(st.Kubeconfig)
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	utils.Highlight("Waiting for the node to become ready...\n")
	if err := bootstrap.WaitNodeReady(ctx, kube, startedAt, 5*time.Minute); err != nil {
		return err
	}
	utils.Success("Started the devbox cluster; Console reconnects to it and its runners come back within a few minutes\n")
	return nil
}
