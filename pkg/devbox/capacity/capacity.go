// Package capacity sizes a runner's worker on a single-node device. A runner has one worker whose limits its
// instances share (the operator fits as many instances as the limits hold), so sizing is: what the node has, minus
// a reserve for k3s, Agent Substrate and the agent, minus what the device's other runners already hold.
package capacity

import (
	"fmt"
	"math"

	"k8s.io/apimachinery/pkg/api/resource"
)

var (
	// ReserveCPU and ReserveMemory are kept for k3s, Agent Substrate, Postgres, RustFS and the deployment operator.
	ReserveCPU    = resource.MustParse("1")
	ReserveMemory = resource.MustParse("3Gi")

	// DefaultInstance is a devbox's default minimum; SmallInstance is used when the default doesn't fit.
	DefaultInstanceCPU    = resource.MustParse("2")
	DefaultInstanceMemory = resource.MustParse("4Gi")
	SmallInstanceMemory   = resource.MustParse("2Gi")
	DefaultInstanceDisk   = resource.MustParse("20Gi")
)

const (
	mib = int64(1 << 20)
	gib = int64(1 << 30)
	// These match the deployment operator's instance sizing (devboxrunner_capacity.go): each worker keeps 128MiB of
	// its memory limit out of instance sizing, and a microVM guest books 4MiB plus 72MiB per GiB of its memory.
	workerMemoryReserve  = 128 * mib
	microVMBaseOverhead  = 4 * mib
	microVMOverheadPerGi = 72 * mib

	// These match the operator's disk sizing too: it keeps DiskReservePercent of the worker's disk for the image
	// cache and snapshot staging, and budgets each instance slot its home plus memory-sized snapshots, its own and
	// SuspendedSnapshotsPerInstance more of suspended instances still on the node.
	DiskReservePercent            = 20
	SuspendedSnapshotsPerInstance = 1
)

type Input struct {
	NodeCPU    resource.Quantity
	NodeMemory resource.Quantity
	// UsedCPU and UsedMemory are the worker limits of the device's other runners.
	UsedCPU    resource.Quantity
	UsedMemory resource.Quantity
	MicroVM    bool

	// InstanceCPU, InstanceMemory and InstanceDisk override the defaults when set.
	InstanceCPU    *resource.Quantity
	InstanceMemory *resource.Quantity
	InstanceDisk   *resource.Quantity
	// MaxInstances caps how many instances run at once; 0 fits as many as the node allows.
	MaxInstances int32
	// DiskBudget is the node disk this runner may fill: its homes, snapshots and, in microVMs, Docker's images.
	// Nil leaves disk out of the plan unless ProposeDiskBudget is set.
	DiskBudget *resource.Quantity
	// ProposeDiskBudget sizes disk for the requested instances, or one if unspecified, using the instance footprint.
	ProposeDiskBudget bool
}

type Plan struct {
	InstanceCPU    resource.Quantity
	InstanceMemory resource.Quantity
	InstanceDisk   resource.Quantity
	WorkerCPU      resource.Quantity
	WorkerMemory   resource.Quantity
	MaxInstances   int32
	// DiskSize is the worker's disk budget (the WorkerPool's diskSize), zero without Input.DiskBudget.
	DiskSize resource.Quantity
}

// Size plans a runner's worker, or explains why it doesn't fit.
func Size(in Input) (*Plan, error) {
	for name, q := range map[string]*resource.Quantity{"CPU": in.InstanceCPU, "memory": in.InstanceMemory, "disk": in.InstanceDisk} {
		if q != nil && q.Sign() <= 0 {
			return nil, fmt.Errorf("a devbox's %s must be more than zero, got %s", name, q.String())
		}
	}
	if in.MaxInstances < 0 {
		return nil, fmt.Errorf("max instances can't be negative, got %d", in.MaxInstances)
	}

	freeCPU := in.NodeCPU.MilliValue() - ReserveCPU.MilliValue() - in.UsedCPU.MilliValue()
	// The worker keeps workerMemoryReserve of its limit out of instance sizing.
	freeMemory := in.NodeMemory.Value() - ReserveMemory.Value() - in.UsedMemory.Value() - workerMemoryReserve

	instanceMemory := DefaultInstanceMemory.Value()
	if in.InstanceMemory != nil {
		instanceMemory = in.InstanceMemory.Value()
	} else if footprint(DefaultInstanceMemory.Value(), in.MicroVM) > freeMemory {
		instanceMemory = SmallInstanceMemory.Value()
	}
	instanceCPU := DefaultInstanceCPU.MilliValue()
	if in.InstanceCPU != nil {
		instanceCPU = in.InstanceCPU.MilliValue()
	} else if instanceCPU > freeCPU && freeCPU >= 1000 {
		// A small device still gets a devbox, with the CPU it has.
		instanceCPU = freeCPU / 1000 * 1000
	}
	disk := DefaultInstanceDisk
	if in.InstanceDisk != nil {
		disk = *in.InstanceDisk
	}

	perInstance := footprint(instanceMemory, in.MicroVM)
	if freeMemory < perInstance || freeCPU < instanceCPU {
		return nil, fmt.Errorf("not enough room for a devbox of %s CPU and %s memory: %s CPU and %s memory are free after %s CPU and %s for the cluster's own services, %s for the worker and %s CPU and %s for other runners",
			milli(instanceCPU), bytes(instanceMemory), milli(max(freeCPU, 0)), bytes(max(freeMemory, 0)),
			ReserveCPU.String(), ReserveMemory.String(), bytes(workerMemoryReserve), in.UsedCPU.String(), in.UsedMemory.String())
	}

	fits := min(freeMemory/perInstance, freeCPU/instanceCPU)
	var diskSize resource.Quantity
	if in.ProposeDiskBudget || in.DiskBudget != nil {
		const usablePercent = 100 - DiskReservePercent
		slot, err := slotDisk(disk, instanceMemory, in.MicroVM)
		if err != nil {
			return nil, err
		}
		if in.DiskBudget != nil {
			if in.DiskBudget.Cmp(*resource.NewQuantity(math.MaxInt64, resource.BinarySI)) > 0 {
				return nil, fmt.Errorf("disk budget %s is too large", in.DiskBudget.String())
			}
			diskSize = *in.DiskBudget
		} else {
			count := min(fits, int64(max(in.MaxInstances, 1)))
			if slot > (math.MaxInt64/100*usablePercent)/count {
				return nil, fmt.Errorf("disk requirements for %d devboxes are too large", count)
			}
			required := slot * count
			// Round up to the smallest budget that leaves enough after the worker's reserve.
			budget := required/usablePercent*100 + (required%usablePercent*100+usablePercent-1)/usablePercent
			diskSize = *resource.NewQuantity(budget, resource.BinarySI)
		}
		budget := diskSize.Value()
		usable := budget/100*usablePercent + budget%100*usablePercent/100
		if usable < slot {
			return nil, fmt.Errorf("not enough disk for a devbox of %s disk and %s memory: it needs %s (its home, snapshots%s), and %s of the %s disk budget is usable after the %d%% kept for images and staging",
				disk.String(), bytes(instanceMemory), bytes(slot), lo(in.MicroVM, " and Docker's disk image", ""), bytes(max(usable, 0)), diskSize.String(), DiskReservePercent)
		}
		fits = min(fits, usable/slot)
	}
	count := int32(fits)
	if in.MaxInstances > 0 && in.MaxInstances < count {
		count = in.MaxInstances
	}

	return &Plan{
		DiskSize:       diskSize,
		InstanceCPU:    *resource.NewMilliQuantity(instanceCPU, resource.DecimalSI),
		InstanceMemory: *resource.NewQuantity(instanceMemory, resource.BinarySI),
		InstanceDisk:   disk,
		WorkerCPU:      *resource.NewMilliQuantity(int64(count)*instanceCPU, resource.DecimalSI),
		WorkerMemory:   *resource.NewQuantity(roundUpMiB(int64(count)*perInstance+workerMemoryReserve), resource.BinarySI),
		MaxInstances:   count,
	}, nil
}

// footprint is what one instance of memory bytes costs the worker, with the microVM's host-side overhead.
func footprint(memory int64, microVM bool) int64 {
	if !microVM {
		return memory
	}
	return memory + microVMBaseOverhead + memory*microVMOverheadPerGi/gib
}

// slotDisk is the node disk one instance slot takes: the home (a durable dir on the node), its own snapshot and
// SuspendedSnapshotsPerInstance more, memory-sized, and in a microVM Docker's disk image. The operator sizes that image to the
// home's size in whole GiB, and until Substrate archives it sparsely, each suspended instance's snapshot holds it
// in full again.
func slotDisk(disk resource.Quantity, memory int64, microVM bool) (int64, error) {
	const snapshots = int64(1 + SuspendedSnapshotsPerInstance)
	if memory > math.MaxInt64/snapshots || disk.Cmp(*resource.NewQuantity(math.MaxInt64-memory*snapshots, resource.BinarySI)) > 0 {
		return 0, fmt.Errorf("disk requirements for a devbox are too large")
	}
	home := disk.Value()
	slot := home + snapshots*memory
	if microVM {
		imageGiB := (home-1)/gib + 1
		if imageGiB > (math.MaxInt64-slot)/gib/snapshots {
			return 0, fmt.Errorf("disk requirements for a microVM devbox are too large")
		}
		slot += snapshots * imageGiB * gib
	}
	return slot, nil
}

func lo(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func roundUpMiB(b int64) int64 {
	return (b + mib - 1) / mib * mib
}

func milli(m int64) string { return resource.NewMilliQuantity(m, resource.DecimalSI).String() }
func bytes(b int64) string { return resource.NewQuantity(b, resource.BinarySI).String() }
