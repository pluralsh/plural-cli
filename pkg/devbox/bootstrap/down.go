package bootstrap

import (
	"fmt"

	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

// RemoveRunner deletes a runner's service; the agent then deletes the DevboxRunner, and the operator drains it.
func (b *Bootstrapper) RemoveRunner(r state.Runner) error {
	if r.ServiceID == "" {
		return nil
	}
	if _, err := b.Console.DeleteClusterService(r.ServiceID); err != nil && !consoleerrors.NotFound(err) {
		return fmt.Errorf("deleting runner %s: %w", r.Name, err)
	}
	b.logf("Deleted runner %s", r.Name)
	return nil
}

// RemoveSubstrateIfLast deletes the project's substrate global service when no other device in the project uses it:
// another device's `up` may have reused it, and deleting it would take Substrate from that device too.
func (b *Bootstrapper) RemoveSubstrateIfLast(project *state.Project, substrate *state.Substrate, clusterID string) error {
	if project == nil || substrate == nil || substrate.GlobalServiceID == "" {
		return nil
	}
	clusters, err := b.Console.ListProjectClusters(project.ID, map[string]string{DeviceTagName: DeviceTagValue})
	if err != nil {
		return fmt.Errorf("listing the project's devices: %w", err)
	}
	var others []string
	for _, c := range clusters {
		if c.ID != clusterID && c.DeletedAt == nil {
			others = append(others, c.Name)
		}
	}
	if len(others) > 0 {
		b.logf("Keeping %s: devices %v still use it", substrate.Name, others)
		return nil
	}
	if err := b.Console.DeleteGlobalService(substrate.GlobalServiceID); err != nil && !consoleerrors.NotFound(err) {
		return fmt.Errorf("deleting global service %s: %w", substrate.Name, err)
	}
	b.logf("Deleted %s", substrate.Name)
	return nil
}

// RemoveCluster takes the cluster out of Console. With detach, Console forgets it without touching what runs on it,
// for when the cluster itself is about to be deleted; otherwise Console has the agent delete its services first.
// Only registrations a devbox setup made are removed.
func (b *Bootstrapper) RemoveCluster(cluster *state.Cluster, detach bool) error {
	if cluster == nil || cluster.ID == "" {
		return nil
	}
	if !cluster.Created {
		b.logf("Left cluster %s in Console: plural devbox didn't register it", cluster.Handle)
		return nil
	}
	var err error
	if detach {
		err = b.Console.DetachCluster(cluster.ID)
	} else {
		err = b.Console.DeleteCluster(cluster.ID)
	}
	if err != nil && !consoleerrors.NotFound(err) {
		return fmt.Errorf("removing cluster %s from Console: %w", cluster.Handle, err)
	}
	b.logf("Removed cluster %s from Console", cluster.Handle)
	return nil
}

// RemoveProjectIfCreated deletes the project when this CLI created it, and reports whether the project is gone (or
// was never this CLI's to delete). Console refuses while anything still lives in it (a cluster it's still draining,
// another device), which only warrants a warning: the caller keeps the record so a later down retries.
func (b *Bootstrapper) RemoveProjectIfCreated(project *state.Project) bool {
	if project == nil || !project.Created {
		return true
	}
	if err := b.Console.DeleteProject(project.ID); err != nil && !consoleerrors.NotFound(err) {
		utils.Warn("Kept project %s: %v. Run plural devbox down again once Console has finished removing the cluster, or delete it in Console.\n", project.Name, err)
		return false
	}
	b.logf("Deleted project %s", project.Name)
	return true
}
