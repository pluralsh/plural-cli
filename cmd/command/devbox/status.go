package devbox

import (
	"fmt"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/k3s"
	"github.com/pluralsh/plural-cli/pkg/devbox/kubeconfig"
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
		running := "stopped (plural devbox start)"
		if k3s.Inspect().UnitActive {
			running = "running"
		}
		fmt.Printf("k3s:        %s (%s), %s\n", st.K3s.Unit, st.K3s.Version, running)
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
			live = runnerStatus(ctx, dyn, r.Name)
		}
		fmt.Printf("  %-12s %-8s %s (%s CPU, %s)  %s\n", r.Name, r.SandboxClass, bootstrap.Devboxes(r.MaxInstances), r.WorkerCPU, r.WorkerMemory, live)
	}
	return nil
}
