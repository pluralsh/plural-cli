package up

import (
	"errors"
	"flag"
	"path/filepath"
	"testing"

	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/manifest"
)

type operatorConsole struct {
	console.ConsoleClient
	calls int
	err   error
}

func (c *operatorConsole) GetDeployToken(id, handle *string) (string, error) {
	c.calls++
	if id == nil || *id != "mgmt-id" || handle != nil {
		return "", errors.New("unexpected management cluster")
	}
	return "", c.err
}

func TestCloudBYOKDryRunDoesNotStartInstallation(t *testing.T) {
	flags := flag.NewFlagSet("up", flag.ContinueOnError)
	dry := flags.Bool("dry-run", true, "")
	ctx := cli.NewContext(cli.NewApp(), flags, nil)
	mock := &operatorConsole{err: errors.New("token unavailable")}
	p := &Plural{}
	p.ConsoleClient = mock
	if err := p.cloudBYOK(ctx, "mgmt-id"); err != nil || mock.calls != 0 {
		t.Fatalf("dry run requested deployment credentials: calls=%d, err=%v", mock.calls, err)
	}
	*dry = false
	if err := p.cloudBYOK(ctx, "mgmt-id"); !errors.Is(err, mock.err) || mock.calls != 1 {
		t.Fatalf("expected a single installation attempt: calls=%d, err=%v", mock.calls, err)
	}
}

func TestAppDomainAlreadyConfigured(t *testing.T) {
	tests := []struct {
		name    string
		project *manifest.ProjectManifest
		want    bool
	}{
		{
			name:    "nil project",
			project: nil,
			want:    false,
		},
		{
			name:    "never asked",
			project: &manifest.ProjectManifest{},
			want:    false,
		},
		{
			name:    "legacy manifest with app domain",
			project: &manifest.ProjectManifest{AppDomain: "apps.example.com"},
			want:    true,
		},
		{
			name:    "explicit skip",
			project: &manifest.ProjectManifest{AppDomainConfigured: true},
			want:    true,
		},
		{
			name: "configured with domain",
			project: &manifest.ProjectManifest{
				AppDomain:           "apps.example.com",
				AppDomainConfigured: true,
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := manifest.AppDomainAlreadyConfigured(tt.project); got != tt.want {
				t.Errorf("AppDomainAlreadyConfigured() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProcessAppDomainPersistsSkip(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	project := &manifest.ProjectManifest{Cluster: "test"}
	if err := project.Write(filepath.Join(dir, "workspace.yaml")); err != nil {
		t.Fatal(err)
	}

	if err := processAppDomain("", project); err != nil {
		t.Fatal(err)
	}

	if !project.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured after skipping domain")
	}
	if project.AppDomain != "" {
		t.Fatalf("expected empty AppDomain, got %q", project.AppDomain)
	}

	loaded, err := manifest.ReadProject(filepath.Join(dir, "workspace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured to be flushed to workspace.yaml")
	}
	if loaded.AppDomain != "" {
		t.Fatalf("expected flushed AppDomain to be empty, got %q", loaded.AppDomain)
	}
}

func TestProcessAppDomainPersistsDomain(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	project := &manifest.ProjectManifest{Cluster: "test", Provider: "aws"}
	if err := project.Write(filepath.Join(dir, "workspace.yaml")); err != nil {
		t.Fatal(err)
	}

	if err := processAppDomain("apps.example.com", project); err != nil {
		t.Fatal(err)
	}

	if !project.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured after setting domain")
	}
	if project.AppDomain != "apps.example.com" {
		t.Fatalf("AppDomain = %q, want apps.example.com", project.AppDomain)
	}

	loaded, err := manifest.ReadProject(filepath.Join(dir, "workspace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured to be flushed to workspace.yaml")
	}
	if loaded.AppDomain != "apps.example.com" {
		t.Fatalf("flushed AppDomain = %q, want apps.example.com", loaded.AppDomain)
	}
}
