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
	cli.IntFlag{Name: "max-instances", Usage: "most devboxes of this runner running at once (default: as many as fit)"},
	cli.StringFlag{Name: "runner-chart-version", Usage: "devbox-runner chart version", Value: bootstrap.DefaultRunnerVersion},
	cli.StringFlag{Name: "charts-url", Usage: "Helm repository (oci:// or https://) with the agent-substrate and devbox-runner charts, e.g. a mirror", Value: bootstrap.ChartsRepository},
}

func (p *Plural) commands() []cli.Command {
	return []cli.Command{
		{
			Name:  "up",
			Usage: "turns this machine into a devbox runner registered with Plural Console",
			Description: "Starts a single-node k3s cluster from the k3s binary already installed (or uses --existing-cluster), checks it can run " +
				"devboxes, registers it in its own Console project, installs the deployment operator, and sets up Agent Substrate and a devbox " +
				"runner. It never downloads or installs k3s or other binaries; when something is missing it says how to get it. Re-running it " +
				"resumes an interrupted setup. On macOS, run k3s in a Lima VM and use --existing-cluster.",
			Flags: append(append(append([]cli.Flag{
				cli.StringFlag{Name: "project", Usage: "Console project for this device; an existing one is reused, which is how devices share a project (default: devbox-<hostname>-<id>)"},
				cli.StringFlag{Name: "name", Usage: "cluster handle in Console (default: same as the default project name)"},
				cli.StringFlag{Name: "substrate-version", Usage: "agent-substrate chart version for a new project", Value: bootstrap.DefaultSubstrateVersion},
				cli.BoolFlag{Name: "skip-checks", Usage: "skip the host probe (for clusters whose admission policy rejects it); set --sandbox explicitly"},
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
			Description: "Deletes the runners, the project's Agent Substrate when this device created it and no other device uses it, " +
				"the cluster's registration (waiting for Console to remove its services), and the project when the CLI created it. " +
				"With --purge it also stops and removes the CLI's k3s cluster and its data. Re-run it to finish what Console hadn't removed yet.",
			Flags: append([]cli.Flag{
				cli.BoolFlag{Name: "purge", Usage: "also stop and delete the k3s cluster the CLI created, with all devbox data"},
				cli.BoolFlag{Name: "print-root-steps", Usage: "print the commands that need root instead of running them"},
				cli.BoolFlag{Name: "yes", Usage: "don't ask for confirmation"},
			}, consoleFlags...),
			Action: p.handleDown,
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
