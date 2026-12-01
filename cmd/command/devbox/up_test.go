package devbox

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

func TestSameAsRecorded(t *testing.T) {
	// First run, or a flag matching the recorded setup.
	assert.NoError(t, sameAsRecorded("--project", "team", ""))
	assert.NoError(t, sameAsRecorded("--project", "", "team"))
	assert.NoError(t, sameAsRecorded("--project", "team", "team"))

	// A different project or cluster on a re-run would strand the first one.
	assert.ErrorContains(t, sameAsRecorded("--project", "other", "team"), "set up with project team")
	assert.ErrorContains(t, sameAsRecorded("--name", "other", "devbox-orin-abc123"), "set up with name devbox-orin-abc123")
}

func TestAutoSandbox(t *testing.T) {
	// The probe's answer wins.
	assert.Equal(t, "microvm", autoSandbox(&state.State{KVMProbed: true, KVM: true}))
	assert.Equal(t, "gvisor", autoSandbox(&state.State{KVMProbed: true, KVM: false}))

	// Without a probe (up --skip-checks), follow the existing runners when they agree.
	unprobed := &state.State{Runners: []state.Runner{{Name: "a", SandboxClass: "microvm"}, {Name: "b", SandboxClass: "microvm"}}}
	assert.Equal(t, "microvm", autoSandbox(unprobed))
	unprobed.Runners = append(unprobed.Runners, state.Runner{Name: "c", SandboxClass: "gvisor"})
	assert.Equal(t, "gvisor", autoSandbox(unprobed))
	assert.Equal(t, "gvisor", autoSandbox(&state.State{}))
}

func TestFirstOf(t *testing.T) {
	assert.Equal(t, "flag", firstOf("flag", "state", "default"))
	assert.Equal(t, "state", firstOf("", "state", "default"))
	assert.Equal(t, "default", firstOf("", "", "default"))
}
