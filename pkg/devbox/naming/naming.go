// Package naming derives the default project name and cluster handle of a device set up by `plural devbox up`.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

const (
	prefix = "devbox-"
	// idLength hex characters of the cluster ID keep names unique across a team's devices with the same hostname.
	idLength = 6
	// maxLength is a DNS label's, which cluster handles follow.
	maxLength = 63
)

var nonAlphanumeric = regexp.MustCompile(`[^a-z0-9]+`)

// Default is devbox-<hostname>-<id>: the hostname lowercased with everything but letters and digits turned into
// '-', and the first 6 hex characters of the SHA-256 of the cluster's kube-system namespace UID, which is stable for
// the life of the cluster. Project names are unique across a Console and hostnames like "ubuntu" repeat, so the
// hostname alone would collide.
func Default(hostname, kubeSystemUID string) string {
	sum := sha256.Sum256([]byte(kubeSystemUID))
	id := hex.EncodeToString(sum[:])[:idLength]

	host := strings.Trim(nonAlphanumeric.ReplaceAllString(strings.ToLower(hostname), "-"), "-")
	if host == "" {
		host = "device"
	}
	if room := maxLength - len(prefix) - 1 - idLength; len(host) > room {
		host = strings.TrimRight(host[:room], "-")
	}
	return prefix + host + "-" + id
}

// SubstrateGlobalService is the name of a project's agent-substrate global service. Global service names are
// unique across a Console, so it carries the project's name.
func SubstrateGlobalService(project string) string {
	return "devbox-substrate-" + project
}

// RunnerGlobalService is the name of the global service the devbox-device catalog entry makes for a project's default
// runners. The CLI never creates it, so it tells a project the catalog set up.
func RunnerGlobalService(project string) string {
	return "devbox-runner-" + project
}

// RunnerDefaults is the name of the service context holding a project's shared runner settings. Service context
// names are unique across a Console, so it carries the project's ID, which, unlike its name, never changes.
func RunnerDefaults(projectID string) string {
	return "devbox-runner-defaults-" + projectID
}

// RunnerService is the name of a runner's service on its device cluster.
func RunnerService(runner string) string {
	return "devbox-runner-" + runner
}
