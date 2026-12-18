package devboxes

import (
	"fmt"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pluralsh/plural-cli/pkg/devbox/state"
)

type action struct {
	title, description, command string
	fields                      []string
}

const (
	runnerName = "Runner name"
	bucket     = "bucket-url"
)

var hints = map[string]string{
	runnerName:             "Required · lowercase letters, digits and hyphens",
	"project":              "Choose a Console project at launch",
	"name":                 "Generated from the hostname",
	"kubeconfig":           "Default kubeconfig path",
	"context":              "Current Kubernetes context",
	"sandbox":              "auto, microvm or gvisor",
	"cpu":                  "CPU per devbox, e.g. 2",
	"memory":               "Memory per devbox, e.g. 4Gi",
	"disk":                 "Disk per devbox, e.g. 20Gi",
	"disk-budget":          "Device disk limit, e.g. 200Gi",
	"max-instances":        "Automatic based on capacity",
	"wait":                 "20m by default · 0 to skip waiting",
	"agent":                "Comma-separated agents, first is default",
	"image":                "Devbox container image",
	"scm-connection":       "Comma-separated Console connection names",
	bucket:                 "Required · s3://, gs:// or azblob://",
	"arch":                 "amd64, arm64 or both separated by a comma",
	"sandboxconfig":        "Optional path to pinned digests",
	"work-dir":             "Optional scratch directory with 1 GiB free",
	"runner-chart-version": "Use the default runner chart",
	"charts-url":           "Use the default chart repository",
}

func actions(st *state.State) []action {
	status := action{"Live status", "Check cluster access, node capabilities and runner health.", "status", nil}
	stage := action{"Stage microVM assets", "Verify and upload sandbox binaries to an object store.", "stage", []string{bucket, "arch", "sandboxconfig", "work-dir"}}
	sizes := []string{"sandbox", "cpu", "memory", "disk", "max-instances", "disk-budget"}
	setup := slices.Concat(sizes, []string{"wait"})
	var list []action
	if st == nil || st.Mode == "" {
		list = append(list,
			action{"Up — Set up local k3s", "Use an installed k3s binary on this Linux machine.", "up", append([]string{"project", "name"}, setup...)},
			action{"Up — Use existing cluster", "Enter a kubeconfig path or context to register this device.", "up --existing-cluster", append([]string{"kubeconfig", "context", "project", "name"}, setup...)},
			status)
	} else {
		switch {
		case removing(st):
			list = append(list, status)
		case st.Unregistered():
			list = append(list, action{"Up — Set up Devbox", "Register this cluster with a project and choose a device name.", "up", slices.Concat([]string{"project", "name"}, setup)}, status)
		case configuredDevice(st):
			list = append(list, action{"Up — Reconfigure Devbox", "Update the default runner on this device.", "up", setup}, status)
		default:
			if st.Cluster == nil {
				setup = append([]string{"name"}, setup...)
			}
			if st.Project == nil {
				setup = append([]string{"project"}, setup...)
			}
			list = append(list, action{"Up — Resume setup", "Continue the interrupted setup on this cluster.", "up", setup}, status)
		}
		if st.Mode == state.ModeK3s {
			list = append(list, action{"Start cluster", "Start the local k3s service.", "start", nil},
				action{"Stop cluster", "Suspend active devboxes in Console first. Data stays on disk.", "stop", nil})
		}
		if configuredDevice(st) {
			shared := []string{"agent", "image", "scm-connection"}
			fields := append([]string{runnerName}, sizes...)
			fields = append(fields, shared...)
			list = append(list, action{"Add runner", "Allocate remaining capacity to a new runner.", "runner add", append(fields, "runner-chart-version", "charts-url")})
			for _, r := range st.Runners {
				if !r.Catalog {
					list = append(list, action{"Remove runner", "Delete a runner and its devboxes. Catalog runners are protected.", "runner remove", []string{runnerName}})
					break
				}
			}
			list = append(list, action{"Manage defaults", "View, edit or clear shared project settings.", "defaults", nil})
		}
	}
	list = append(list, stage)
	if st != nil {
		switch {
		case st.Unregistered():
			if st.Mode == state.ModeExisting {
				list = append(list, action{"Forget local configuration", "Remove local settings and the CLI-installed operator. Keep the cluster.", "down --forget", nil})
			}
		case removing(st):
			list = append(list, action{"Down — Finish removal", "Continue removing the device and its services from Console.", "down", nil})
		case configuredDevice(st):
			list = append(list, action{"Down — Remove setup", "Remove this device and its devboxes from Console. Keep the cluster.", "down", nil})
		default:
			list = append(list, action{"Down — Remove partial setup", "Remove the incomplete registration and its devboxes.", "down", nil})
		}
		if st.Mode == state.ModeK3s {
			list = append(list, action{"Purge local k3s", "Delete the CLI-managed k3s cluster, registration and all devbox data.", "down --purge", nil})
		}
	}
	return list
}

func removing(st *state.State) bool {
	return len(st.PendingRunners) > 0 || (st.Cluster != nil && st.Substrate == nil && len(st.Runners) == 0)
}

func configuredDevice(st *state.State) bool {
	return !removing(st) && st.Project != nil && st.Cluster != nil && !st.SetupPending && slices.ContainsFunc(st.Runners, func(r state.Runner) bool { return r.Catalog })
}

func defaultActions() []action {
	return []action{
		{"View defaults", "Read the project settings used by new runners.", "defaults get", nil},
		{"Edit defaults", "Changes affect new runners across all devices in the project.", "defaults set", []string{"agent", "image", "scm-connection", "cpu", "memory", "disk"}},
		{"Clear defaults", "Clear shared defaults for new runners across the entire project.", "defaults set --clear", nil},
	}
}

var validRunner = regexp.MustCompile("^[a-z0-9]([-a-z0-9]{0,40}[a-z0-9])?$")

func validate(key, value string) error {
	switch key {
	case "project":
		if runtime.GOOS == "windows" && value == "" {
			return fmt.Errorf("enter a Console project name")
		}
	case runnerName:
		if !validRunner.MatchString(value) {
			return fmt.Errorf("enter a valid runner name (1–42 characters)")
		}
	case bucket:
		u, err := url.Parse(value)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "s3" && u.Scheme != "gs" && u.Scheme != "azblob") {
			return fmt.Errorf("enter a bucket URL using s3, gs or azblob")
		}
	case "max-instances":
		if n, err := strconv.ParseInt(value, 10, 32); value != "" && (err != nil || n < 1) {
			return fmt.Errorf("enter a positive instance count")
		}
	case "wait":
		if d, err := time.ParseDuration(value); value != "" && (err != nil || d < 0) {
			return fmt.Errorf("enter a duration such as 20m or 0")
		}
	case "sandbox":
		if value != "" && value != "auto" && value != "gvisor" && value != "microvm" {
			return fmt.Errorf("choose auto, gvisor or microvm")
		}
	}
	return nil
}

// The CLI expects flags before the positional runner name. Never pass a
// shell command or suppress privilege prompts.
func (a action) args(values map[string]string) []string {
	args := append([]string{"devbox"}, strings.Fields(a.command)...)
	// Windows pipes cannot run survey. Show --yes in the review and use
	// the explicit destructive-action confirmation in the TUI for down.
	if runtime.GOOS == "windows" && strings.HasPrefix(a.command, "down") {
		args = append(args, "--yes")
	}
	for _, key := range a.fields {
		v := values[key]
		if key == runnerName || v == "" {
			continue
		}
		items := []string{v}
		if key == "agent" || key == "scm-connection" || key == "arch" {
			items = strings.Split(v, ",")
		}
		for _, item := range items {
			if s := strings.TrimSpace(item); s != "" {
				args = append(args, "--"+key+"="+s)
			}
		}
	}
	if name := values[runnerName]; name != "" {
		args = append(args, name)
	}
	return args
}
