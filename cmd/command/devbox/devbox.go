package devbox

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/client"
	"github.com/pluralsh/plural-cli/pkg/devbox/bootstrap"
	"github.com/pluralsh/plural-cli/pkg/devbox/microvmassets"
	"github.com/pluralsh/plural-cli/pkg/utils"
)

type Plural struct {
	client.Plural
}

func Command(clients client.Plural) cli.Command {
	p := Plural{Plural: clients}
	return cli.Command{
		Name:        "devbox",
		Usage:       "tooling for plural devboxes",
		Subcommands: p.commands(),
		Category:    "Workspace",
	}
}

var consoleFlags = []cli.Flag{
	cli.StringFlag{Name: "token", Usage: "console token", EnvVar: "PLURAL_CONSOLE_TOKEN"},
	cli.StringFlag{Name: "url", Usage: "console url address", EnvVar: "PLURAL_CONSOLE_URL"},
}

var clusterFlags = []cli.Flag{
	cli.BoolFlag{Name: "existing-cluster", Usage: "use an existing cluster (--kubeconfig/--context) instead of starting k3s"},
	cli.StringFlag{Name: "kubeconfig", Usage: "kubeconfig of the existing cluster"},
	cli.StringFlag{Name: "context", Usage: "kubeconfig context of the existing cluster"},
}

var sizingFlags = []cli.Flag{
	cli.StringFlag{Name: "sandbox", Usage: "sandbox for devboxes: auto (microvm when the node has /dev/kvm, else gvisor), microvm or gvisor", Value: "auto"},
	cli.StringSliceFlag{Name: "agent", Usage: "coding agent for devboxes (claude, codex, opencode, gemini, pi); repeatable, the first is the default (default: claude)"},
	cli.StringFlag{Name: "image", Usage: "devbox environment image (default: Plural's devbox-fat)"},
	cli.StringSliceFlag{Name: "scm-connection", Usage: "Console SCM connection devboxes may use for git credentials; repeatable"},
	cli.StringFlag{Name: "cpu", Usage: "CPU per devbox (default 2, less on small devices)"},
	cli.StringFlag{Name: "memory", Usage: "memory per devbox (default 4Gi, 2Gi when that doesn't fit)"},
	cli.StringFlag{Name: "disk", Usage: "disk per devbox (default 20Gi)"},
	cli.IntFlag{Name: "max-instances", Usage: "most devboxes of this runner running at once (default: as many as fit, or one for a new WSL budget proposal)"},
	cli.StringFlag{Name: "disk-budget", Usage: "node disk this runner's devboxes may fill, e.g. 80Gi. On WSL, confirm a proposed budget interactively or set this flag. Elsewhere, defaults to free space under /var/lib/ate less other runners' budgets"},
	cli.StringFlag{Name: "runner-chart-version", Usage: "devbox-runner chart version", Value: bootstrap.DefaultRunnerVersion},
	cli.StringFlag{Name: "charts-url", Usage: "Helm repository (oci:// or https://) with the agent-substrate and devbox-runner charts, e.g. a mirror", Value: bootstrap.ChartsRepository},
}

func (p *Plural) commands() []cli.Command {
	return []cli.Command{
		{
			Name:  "up",
			Usage: "turns this machine into a devbox runner registered with Plural Console",
			Description: "Starts a single-node k3s cluster from the k3s binary already installed (or uses --existing-cluster), checks it can run " +
				"devboxes, registers it in a Console project set up by the devbox-device entry of the service catalog, and installs the deployment " +
				"operator. Console then deploys the project's Agent Substrate and a default runner, sized from this device's CPU, memory and disk. " +
				"It never downloads or installs k3s or other binaries; when something is missing it says how to get it. Re-running it " +
				"resumes an interrupted setup, and re-plans the default runner's sizes. On macOS, run k3s in a Lima VM and use --existing-cluster.",
			Flags: append(append(append([]cli.Flag{
				cli.StringFlag{Name: "project", Usage: "Console project for this device, set up by the devbox-device service catalog entry (default: pick one)"},
				cli.StringFlag{Name: "name", Usage: "cluster handle in Console (default: devbox-<hostname>-<id>)"},
				cli.BoolFlag{Name: "skip-checks", Usage: "skip the host probe (for clusters whose admission policy rejects it); set --sandbox and --disk-budget explicitly"},
				cli.BoolFlag{Name: "print-root-steps", Usage: "print the commands that need root instead of running them"},
				cli.BoolFlag{Name: "yes", Usage: "don't ask before running commands with sudo"},
				cli.DurationFlag{Name: "wait", Usage: "how long to wait for the runner to become ready (0 doesn't wait)", Value: 20 * time.Minute},
			}, clusterFlags...), sizingFlags...), consoleFlags...),
			Action: p.handleUp,
		},
		{
			Name:  "stop",
			Usage: "stops this machine's devbox cluster to free its CPU and memory, keeping all its data",
			Flags: []cli.Flag{
				cli.BoolFlag{Name: "print-root-steps", Usage: "print the commands that need root instead of running them"},
				cli.BoolFlag{Name: "yes", Usage: "don't ask before running commands with sudo"},
			},
			Action: p.handleStop,
		},
		{
			Name:  "start",
			Usage: "starts this machine's devbox cluster again after plural devbox stop",
			Flags: []cli.Flag{
				cli.BoolFlag{Name: "print-root-steps", Usage: "print the commands that need root instead of running them"},
				cli.BoolFlag{Name: "yes", Usage: "don't ask before running commands with sudo"},
			},
			Action: p.handleStart,
		},
		{
			Name:   "status",
			Usage:  "shows this machine's devbox setup",
			Action: p.handleStatus,
		},
		{
			Name:  "down",
			Usage: "removes this machine's devbox setup from Console",
			Description: "Removes the runners, Agent Substrate's SandboxConfigs and the cluster's registration (waiting for Console to remove " +
				"its services). The project and its global services are the service catalog's and stay for the project's other devices. " +
				"With --purge it also stops and removes the CLI's k3s cluster and its data. Re-run it to finish what Console hadn't removed yet.",
			Flags: append([]cli.Flag{
				cli.BoolFlag{Name: "forget", Usage: "after down, remove the CLI-installed operator and local configuration while keeping the existing cluster"},
				cli.BoolFlag{Name: "purge", Usage: "also stop and delete the k3s cluster the CLI created, with all devbox data"},
				cli.BoolFlag{Name: "print-root-steps", Usage: "print the commands that need root instead of running them"},
				cli.BoolFlag{Name: "yes", Usage: "don't ask for confirmation"},
			}, consoleFlags...),
			Action: p.handleDown,
		},
		{
			Name:  "defaults",
			Usage: "manages the runner settings the devices of this machine's project share",
			Description: "Shared settings live in a service context of the project, so every device in it uses them: runner add takes them " +
				"where no flag is given. The default runner plural devbox up registers takes only cpu, memory and disk from them, as its " +
				"agents, image and SCM connections come from the project's devbox-device service catalog entry. Sizing that depends on the device (--max-instances, --disk-budget, " +
				"--sandbox) stays per device. Reading them needs read access to the project, and saving them write access. " +
				"Runners that exist already keep their settings.",
			Subcommands: []cli.Command{
				{
					Name:   "get",
					Usage:  "shows the project's shared runner settings",
					Flags:  consoleFlags,
					Action: p.handleDefaultsGet,
				},
				{
					Name:   "set",
					Usage:  "saves the project's shared runner settings, keeping the ones not given unless --clear is set",
					Flags:  append(append([]cli.Flag{}, defaultsFlags...), consoleFlags...),
					Action: p.handleDefaultsSet,
				},
			},
		},
		{
			Name:  "runner",
			Usage: "manages the devbox runners on this machine's cluster",
			Subcommands: []cli.Command{
				{
					Name:      "add",
					Usage:     "adds a runner, sized to what's left on the node",
					ArgsUsage: "NAME",
					Flags:     append(append([]cli.Flag{}, sizingFlags...), consoleFlags...),
					Action:    p.handleRunnerAdd,
				},
				{
					Name:      "remove",
					Usage:     "removes a runner",
					ArgsUsage: "NAME",
					Flags:     consoleFlags,
					Action:    p.handleRunnerRemove,
				},
			},
		},
		{
			Name:  "stage",
			Usage: "stages the microvm sandbox binaries into an object store",
			Description: "Downloads cloud-hypervisor, virtiofsd and the Kata guest kernel and rootfs, verifies them against the " +
				"digests pinned by the agent-substrate chart, and uploads them to microvm-assets/<arch>/<sha256> in the bucket. " +
				"Run it from a workstation with egress to GitHub and write access to the bucket; it is idempotent.\n\n" +
				"Auth uses each cloud's standard credential chain: for s3:// the AWS SDK default chain (env vars, shared config and " +
				"profiles, SSO, assume-role, instance roles), for gs:// application default credentials, falling back to your active `gcloud auth login`, for azblob:// " +
				"DefaultAzureCredential. Bucket URLs accept provider options, e.g. s3://bucket?region=us-east-2&profile=prod.\n\n" +
				"Example: plural devbox stage --bucket-url 's3://my-assets?region=us-east-2'",
			Flags: []cli.Flag{
				cli.StringFlag{
					Name:  "bucket-url",
					Usage: "blob URL of the asset bucket, e.g. s3://bucket?region=us-east-1, gs://bucket or azblob://container",
				},
				cli.StringSliceFlag{
					Name:  "arch",
					Usage: "architecture to stage (amd64, arm64); repeatable (default: amd64)",
				},
				cli.StringFlag{
					Name:  "sandboxconfig",
					Usage: "microvm SandboxConfig `FILE` to read pinned digests from, instead of the built-in ones",
				},
				cli.StringFlag{
					Name:  "work-dir",
					Usage: "scratch directory, needs ~1GiB free",
				},
				cli.StringFlag{
					Name:  "kata-version",
					Usage: "Kata Containers release to take the guest kernel, rootfs and virtiofsd from",
					Value: microvmassets.DefaultKataVersion,
				},
				cli.StringFlag{
					Name:  "cloud-hypervisor-version",
					Usage: "Cloud Hypervisor release",
					Value: microvmassets.DefaultCloudHypervisorVersion,
				},
				cli.StringFlag{
					Name:  "release-base-url",
					Usage: "where GitHub releases are downloaded from, for internal mirrors with the same path layout",
					Value: microvmassets.DefaultReleaseBaseURL,
				},
				cli.DurationFlag{
					Name:  "timeout",
					Usage: "overall deadline",
					Value: 30 * time.Minute,
				},
			},
			Action: handleStageMicrovmAssets,
		},
	}
}

// signalContext is cancelled on Ctrl-C, so long waits stop cleanly.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func handleStageMicrovmAssets(c *cli.Context) error {
	bucketURL := c.String("bucket-url")
	if bucketURL == "" {
		return fmt.Errorf("--bucket-url is required")
	}

	ctx, cancel := signalContext()
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, c.Duration("timeout"))
	defer cancelTimeout()

	arches := c.StringSlice("arch")
	if len(arches) == 0 {
		arches = []string{"amd64"}
	}

	err := microvmassets.Run(ctx, microvmassets.Options{
		BucketURL:      bucketURL,
		SandboxConfig:  c.String("sandboxconfig"),
		Arches:         arches,
		WorkDir:        c.String("work-dir"),
		KataVersion:    c.String("kata-version"),
		CHVersion:      c.String("cloud-hypervisor-version"),
		ReleaseBaseURL: c.String("release-base-url"),
		Logf:           func(format string, args ...any) { utils.Highlight(strings.TrimSuffix(format, "\n")+"\n", args...) },
	})
	if err != nil {
		return err
	}
	utils.Success("microvm assets are staged\n")
	return nil
}
