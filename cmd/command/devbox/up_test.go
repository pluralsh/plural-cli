package devbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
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

func TestFirstOf(t *testing.T) {
	assert.Equal(t, "flag", firstOf("flag", "state", "default"))
	assert.Equal(t, "state", firstOf("", "state", "default"))
	assert.Equal(t, "default", firstOf("", "", "default"))
}
