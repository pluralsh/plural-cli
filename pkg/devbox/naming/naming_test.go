package naming_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pluralsh/plural-cli/pkg/devbox/naming"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func TestDefault(t *testing.T) {
	const uid = "0b6a8f9e-2c1d-4e5f-8a7b-9c0d1e2f3a4b"
	id := naming.Default("x", uid)[len("devbox-x-"):]

	tests := []struct {
		name, hostname, want string
	}{
		{name: "plain", hostname: "orin-nano", want: "devbox-orin-nano-" + id},
		{name: "lowercased and sanitized", hostname: "Sebastian's MacBook.local", want: "devbox-sebastian-s-macbook-local-" + id},
		{name: "trims separators", hostname: "--jetson--", want: "devbox-jetson-" + id},
		{name: "empty hostname", hostname: "", want: "devbox-device-" + id},
		{name: "only symbols", hostname: "___", want: "devbox-device-" + id},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := naming.Default(tt.hostname, uid)
			assert.Equal(t, tt.want, got)
			assert.Regexp(t, dnsLabel, got)
		})
	}
}

func TestDefaultIsStableAndUnique(t *testing.T) {
	a := naming.Default("ubuntu", "uid-a")
	assert.Equal(t, a, naming.Default("ubuntu", "uid-a"))
	assert.NotEqual(t, a, naming.Default("ubuntu", "uid-b"))
	assert.Regexp(t, `^devbox-ubuntu-[0-9a-f]{6}$`, a)
}

func TestDefaultTruncatesLongHostnames(t *testing.T) {
	got := naming.Default(strings.Repeat("a", 40)+"-"+strings.Repeat("b", 40), "uid")
	assert.LessOrEqual(t, len(got), 63)
	assert.Regexp(t, dnsLabel, got)
	assert.Regexp(t, `-[0-9a-f]{6}$`, got)

	// A cut that lands on a separator doesn't leave "--".
	got = naming.Default(strings.Repeat("a", 48)+"-b", "uid")
	assert.NotContains(t, got, "--")
	assert.Regexp(t, dnsLabel, got)
}

func TestServiceNames(t *testing.T) {
	assert.Equal(t, "devbox-substrate-team-devices", naming.SubstrateGlobalService("team-devices"))
	assert.Equal(t, "devbox-runner-default", naming.RunnerService("default"))
}
