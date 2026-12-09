package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"time"

	consoleclient "github.com/pluralsh/console/go/client"
	"k8s.io/apimachinery/pkg/util/wait"

	consoleerrors "github.com/pluralsh/plural-cli/pkg/console/errors"
	"github.com/pluralsh/plural-cli/pkg/devbox/state"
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

// ClusterGone reports whether Console no longer has the cluster, as after it was detached there.
func (b *Bootstrapper) ClusterGone(cluster *state.Cluster) (bool, error) {
	if cluster == nil || cluster.ID == "" {
		return true, nil
	}
	existing, err := b.Console.GetCluster(&cluster.ID, nil)
	if consoleerrors.NotFound(err) || (err == nil && existing == nil) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("looking up cluster %s in Console: %w", cluster.Handle, err)
	}
	return false, nil
}

// RemoveCluster takes the cluster out of Console and reports whether it's gone. With detach, Console forgets it
// without touching what runs on it, for when the cluster itself is about to be deleted. Otherwise Console has the
// agent delete the cluster's services first, in the background: RemoveCluster waits up to timeout for that, and a
// later call picks up a deletion still in progress. Only registrations a devbox setup made are removed.
func (b *Bootstrapper) RemoveCluster(ctx context.Context, cluster *state.Cluster, detach bool, timeout time.Duration) (bool, error) {
	if cluster == nil || cluster.ID == "" {
		return true, nil
	}
	if !cluster.Created {
		b.logf("Left cluster %s in Console: plural devbox didn't register it", cluster.Handle)
		return true, nil
	}
	if detach {
		if err := b.Console.DetachCluster(cluster.ID); err != nil && !consoleerrors.NotFound(err) {
			return false, fmt.Errorf("detaching cluster %s from Console: %w", cluster.Handle, err)
		}
		b.logf("Removed cluster %s from Console", cluster.Handle)
		return true, nil
	}

	gone := func() (bool, *consoleclient.ClusterFragment, error) {
		existing, err := b.Console.GetCluster(&cluster.ID, nil)
		if consoleerrors.NotFound(err) || (err == nil && existing == nil) {
			return true, nil, nil
		}
		return false, existing, err
	}
	done, existing, err := gone()
	if err != nil || done {
		return done, err
	}
	if existing.DeletedAt == nil {
		if err := b.Console.DeleteCluster(cluster.ID); err != nil && !consoleerrors.NotFound(err) {
			return false, fmt.Errorf("removing cluster %s from Console: %w", cluster.Handle, err)
		}
	}
	b.logf("Console is removing cluster %s and its services...", cluster.Handle)
	err = wait.PollUntilContextTimeout(ctx, 5*time.Second, timeout, true, func(context.Context) (bool, error) {
		done, _, err := gone()
		return done, err
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			b.logf("Cluster %s is still being removed. plural devbox down picks it up again; if the cluster can't reach Console "+
				"anymore, its agent can't finish, so detach the cluster in Console instead", cluster.Handle)
			return false, nil
		}
		return false, err
	}
	b.logf("Removed cluster %s from Console", cluster.Handle)
	return true, nil
}
