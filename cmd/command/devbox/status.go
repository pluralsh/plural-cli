package devbox

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
	"github.com/pluralsh/plural-cli/pkg/devbox/preflight"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

func (p *Plural) handleStatus(_ *cli.Context) error {
	st, err := state.Load()
	if err != nil {
		return err
	}
	if st == nil {
		fmt.Println("No devbox setup on this machine. Run plural devbox up to create one.")
		return nil
	}

	fmt.Printf("Console:    %s\n", st.ConsoleURL)
	if st.Project != nil {
		fmt.Printf("Project:    %s\n", st.Project.Name)
	}
	if st.Cluster != nil {
		fmt.Printf("Cluster:    %s\n", st.Cluster.Handle)
	}
	fmt.Printf("Mode:       %s\n", st.Mode)
	if st.K3s != nil {
		fmt.Printf("k3s:        %s (%s)\n", st.K3s.Unit, st.K3s.Version)
	}
	if st.Arch != "" {
		fmt.Printf("Node:       %s, KVM %t\n", st.Arch, st.KVM)
	}
	if st.Substrate != nil {
		fmt.Printf("Substrate:  %s\n", st.Substrate.Name)
	}

	ctx, cancel := signalContext()
	defer cancel()
	kube, dyn, err := clients(st.Kubeconfig)
	if err == nil {
		err = kubeconfig.Verify(ctx, kube, st.KubeSystemUID)
	}
	if err != nil {
		utils.Warn("Cluster:    unreachable (%v)\n", err)
		dyn = nil
	}

	if len(st.Runners) == 0 {
		fmt.Println("Runners:    none")
		return nil
	}
	fmt.Println("Runners:")
	for _, r := range st.Runners {
		live := "unknown"
		if dyn != nil {
			exists, ready, message, err := bootstrap.RunnerStatus(ctx, dyn, r.Name)
			switch {
			case err != nil:
				live = err.Error()
			case !exists:
				live = "not deployed yet"
			case ready:
				live = "ready"
			default:
				live = "not ready: " + message
			}
		}
		fmt.Printf("  %-12s %-8s up to %d devboxes (%s CPU, %s)  %s\n", r.Name, r.SandboxClass, r.MaxInstances, r.WorkerCPU, r.WorkerMemory, live)
	}
	return nil
}

func (p *Plural) handleCheck(c *cli.Context) error {
	if err := refuseRoot(); err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()

	var path, expectedUID string
	switch {
	case c.Bool("existing-cluster"):
		tmp, err := os.CreateTemp("", "devbox-check-kubeconfig-")
		if err != nil {
			return err
		}
		_ = tmp.Close()
		defer os.Remove(tmp.Name())
		if err := kubeconfig.Pin(c.String("kubeconfig"), c.String("context"), tmp.Name()); err != nil {
			return err
		}
		path = tmp.Name()
	default:
		st, err := state.Load()
		if err != nil {
			return err
		}
		if st != nil && st.Kubeconfig != "" {
			path, expectedUID = st.Kubeconfig, st.KubeSystemUID
			break
		}
		// No cluster yet: check what plural devbox up needs to start one.
		return checkHost()
	}

	kube, _, err := clients(path)
	if err != nil {
		return err
	}
	// The probe creates a pod: only on the cluster this machine's setup recorded.
	if expectedUID != "" {
		if err := kubeconfig.Verify(ctx, kube, expectedUID); err != nil {
			return err
		}
	}
	report, err := preflight.Run(ctx, kube, preflight.Options{Sandbox: c.String("sandbox"), SkipProbe: c.Bool("skip-checks")})
	if err != nil {
		return err
	}
	printReport(report)
	if report.Failed() {
		return errors.New("some checks failed")
	}
	return nil
}

// checkHost reports whether plural devbox up can start its k3s cluster here.
func checkHost() error {
	if runtime.GOOS != "linux" {
		fmt.Println("On macOS, run k3s 1.37+ in a Lima VM and check it with plural devbox check --existing-cluster --kubeconfig <its kubeconfig>.")
		return nil
	}
	var problems []string
	bin, err := k3s.FindBinary()
	switch {
	case errors.Is(err, k3s.ErrNotInstalled):
		problems = append(problems, k3s.InstallGuidance(""))
	case err != nil:
		problems = append(problems, err.Error())
	default:
		if ok, err := k3s.Supported(bin.Version); err != nil || !ok {
			problems = append(problems, k3s.InstallGuidance(bin.Version))
		} else {
			utils.Success("✓ k3s %s at %s\n", bin.Version, bin.Path)
		}
	}
	host := k3s.Inspect()
	if !k3s.UnitInstalled() || !host.UnitActive {
		problems = append(problems, host.Problems()...)
	}
	for _, w := range host.Warnings() {
		utils.Warn("! %s\n", w)
	}
	if len(problems) == 0 {
		utils.Success("✓ this machine can run the devbox cluster; plural devbox up starts it and checks the node\n")
		return nil
	}
	for _, problem := range problems {
		utils.Error("✗ %s\n", strings.TrimSpace(problem))
	}
	return errors.New("this machine can't run the devbox cluster yet")
}
