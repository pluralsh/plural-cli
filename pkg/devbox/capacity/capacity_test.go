package capacity_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/pluralsh/plural-cli/pkg/devbox/capacity"
)

func q(s string) resource.Quantity { return resource.MustParse(s) }
func qp(s string) *resource.Quantity {
	v := resource.MustParse(s)
	return &v
}

func TestSizeFillsTheNode(t *testing.T) {
	// 16Gi, 8 CPU: 13184Mi and 7 CPU free after the cluster's reserve and the worker's 128Mi, so three default
	// 2 CPU / 4Gi devboxes, in a worker limited to 3*4Gi plus the 128Mi the operator keeps out of instance sizing.
	plan, err := capacity.Size(capacity.Input{NodeCPU: q("8"), NodeMemory: q("16Gi")})
	require.NoError(t, err)
	assert.Equal(t, int32(3), plan.MaxInstances)
	assert.Equal(t, "4Gi", plan.InstanceMemory.String())
	assert.Equal(t, "2", plan.InstanceCPU.String())
	assert.Equal(t, "6", plan.WorkerCPU.String())
	assert.Equal(t, "12416Mi", plan.WorkerMemory.String())
	assert.Equal(t, "20Gi", plan.InstanceDisk.String())
}

func TestSizeSmallDevice(t *testing.T) {
	// An 8GB Jetson reports about 7.4Gi allocatable: the default 4Gi devbox fits once.
	plan, err := capacity.Size(capacity.Input{NodeCPU: q("6"), NodeMemory: q("7600Mi")})
	require.NoError(t, err)
	assert.Equal(t, int32(1), plan.MaxInstances)
	assert.Equal(t, "4Gi", plan.InstanceMemory.String())

	// With a microVM's overhead it doesn't, so the devbox shrinks to 2Gi.
	plan, err = capacity.Size(capacity.Input{NodeCPU: q("6"), NodeMemory: q("7Gi"), MicroVM: true})
	require.NoError(t, err)
	assert.Equal(t, "2Gi", plan.InstanceMemory.String())
	assert.Equal(t, int32(1), plan.MaxInstances)
}

func TestSizeMicroVMOverhead(t *testing.T) {
	// 4Gi guests book 4Mi + 4*72Mi = 292Mi extra each (4388Mi), so the 12400Mi free on a 15600Mi node holds 3 gVisor
	// devboxes but only 2 microVMs.
	plain, err := capacity.Size(capacity.Input{NodeCPU: q("16"), NodeMemory: q("15600Mi")})
	require.NoError(t, err)
	assert.Equal(t, int32(3), plain.MaxInstances)

	plan, err := capacity.Size(capacity.Input{NodeCPU: q("16"), NodeMemory: q("15600Mi"), MicroVM: true})
	require.NoError(t, err)
	assert.Equal(t, int32(2), plan.MaxInstances)
	assert.Equal(t, "8904Mi", plan.WorkerMemory.String())
}

func TestSizeSharesTheNodeWithOtherRunners(t *testing.T) {
	plan, err := capacity.Size(capacity.Input{NodeCPU: q("8"), NodeMemory: q("16Gi"), UsedCPU: q("4"), UsedMemory: q("8Gi")})
	require.NoError(t, err)
	assert.Equal(t, int32(1), plan.MaxInstances)

	_, err = capacity.Size(capacity.Input{NodeCPU: q("8"), NodeMemory: q("16Gi"), UsedCPU: q("6"), UsedMemory: q("12Gi")})
	assert.ErrorContains(t, err, "not enough room")
}

func TestSizeHonoursOverrides(t *testing.T) {
	plan, err := capacity.Size(capacity.Input{
		NodeCPU: q("32"), NodeMemory: q("64Gi"),
		InstanceCPU: qp("4"), InstanceMemory: qp("8Gi"), InstanceDisk: qp("50Gi"), MaxInstances: 2,
	})
	require.NoError(t, err)
	assert.Equal(t, int32(2), plan.MaxInstances)
	assert.Equal(t, "8", plan.WorkerCPU.String())
	assert.Equal(t, "16512Mi", plan.WorkerMemory.String())
	assert.Equal(t, "50Gi", plan.InstanceDisk.String())
}

func TestSizeFitsTheDiskBudget(t *testing.T) {
	// 80% of 200Gi is 160Gi. A gVisor slot takes a 20Gi home and two 4Gi snapshots, 28Gi: five fit, where CPU and
	// memory would allow 15.
	plan, err := capacity.Size(capacity.Input{NodeCPU: q("32"), NodeMemory: q("64Gi"), DiskBudget: qp("200Gi")})
	require.NoError(t, err)
	assert.Equal(t, int32(5), plan.MaxInstances)
	assert.Equal(t, "200Gi", plan.DiskSize.String())

	// A microVM slot also holds Docker's 20Gi image twice, running and suspended: 68Gi, so two fit.
	plan, err = capacity.Size(capacity.Input{NodeCPU: q("32"), NodeMemory: q("64Gi"), MicroVM: true, DiskBudget: qp("200Gi")})
	require.NoError(t, err)
	assert.Equal(t, int32(2), plan.MaxInstances)

	// The image is the disk in whole GiB, rounded up, as the operator sizes it.
	plan, err = capacity.Size(capacity.Input{NodeCPU: q("32"), NodeMemory: q("64Gi"), MicroVM: true, InstanceDisk: qp("10500Mi"), DiskBudget: qp("100Gi")})
	require.NoError(t, err)
	// 80Gi over 10500Mi + 8Gi + 2*11Gi (about 40.3Gi).
	assert.Equal(t, int32(1), plan.MaxInstances)

	_, err = capacity.Size(capacity.Input{NodeCPU: q("32"), NodeMemory: q("64Gi"), DiskBudget: qp("30Gi")})
	assert.ErrorContains(t, err, "not enough disk")

	plan, err = capacity.Size(capacity.Input{NodeCPU: q("32"), NodeMemory: q("64Gi")})
	require.NoError(t, err)
	assert.True(t, plan.DiskSize.IsZero(), "without a budget disk stays out of the plan")
}

func TestSizeTooSmall(t *testing.T) {
	_, err := capacity.Size(capacity.Input{NodeCPU: q("2"), NodeMemory: q("4Gi")})
	assert.ErrorContains(t, err, "not enough room")
}

func TestSizeRejectsDiskOverflow(t *testing.T) {
	in := capacity.Input{
		NodeCPU: q("32"), NodeMemory: q("64Gi"), MicroVM: true,
		InstanceDisk: qp("6Ei"), ProposeDiskBudget: true,
	}
	_, err := capacity.Size(in)
	assert.ErrorContains(t, err, "disk requirements for a microVM devbox are too large")

	in.ProposeDiskBudget, in.DiskBudget = false, qp("200Gi")
	_, err = capacity.Size(in)
	assert.ErrorContains(t, err, "disk requirements for a microVM devbox are too large")
}

func TestSizeRejectsZeroAndNegative(t *testing.T) {
	node := capacity.Input{NodeCPU: q("8"), NodeMemory: q("16Gi")}

	in := node
	in.InstanceCPU = qp("0")
	_, err := capacity.Size(in)
	assert.ErrorContains(t, err, "CPU must be more than zero")

	in = node
	in.InstanceMemory = qp("-1Gi")
	_, err = capacity.Size(in)
	assert.ErrorContains(t, err, "memory must be more than zero")

	in = node
	in.MaxInstances = -1
	_, err = capacity.Size(in)
	assert.ErrorContains(t, err, "can't be negative")
}
