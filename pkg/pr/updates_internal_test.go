package pr

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Apply rejects invalid regexes before it gets here (validateRegexes), so this exercises recursiveReplace directly:
// a nested regex that doesn't compile used to panic out of ReplaceAllFunc.
func TestRecursiveReplaceReturnsNestedErrors(t *testing.T) {
	data := []byte("image: nginx:v1\n")

	var (
		res []byte
		err error
	)
	require.NotPanics(t, func() {
		// the first regex matches, so the invalid second one is only compiled while recursing
		res, err = recursiveReplace(data, []string{`image: (.*)`, `(v[0-9]`}, []byte("v2"))
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing closing )")
	assert.Equal(t, data, res, "the input comes back unchanged")
}

func TestRecursiveReplaceReplacesNestedMatches(t *testing.T) {
	res, err := recursiveReplace([]byte("image: nginx:v1\n"), []string{`image: .*`, `v[0-9]+`}, []byte("v2"))
	require.NoError(t, err)
	assert.Equal(t, "image: nginx:v2\n", string(res))
}
