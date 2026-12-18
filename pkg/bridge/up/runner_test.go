package up

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pluralsh/plural-cli/pkg/api"
	"github.com/pluralsh/plural-cli/pkg/manifest"
)

func TestCloudBYOKPreparesThenInstalls(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "selected")
	data := `apiVersion: v1
kind: Config
current-context: local-dev
contexts:
- name: local-dev
  context: {cluster: selected, user: local-user}
users:
- name: local-user
  user: {token: test-only}
clusters:
- name: selected
  cluster: {server: https://kube.example.test}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var calls int
	failure := errors.New("installation failed")
	runner := LiveRunner{installOperator: func(_ context.Context, id, file, kubeContext string, replace bool) error {
		calls++
		if id != "mgmt-id" || file != path || kubeContext != "local-dev" || replace {
			t.Fatalf("unexpected operator target %q %q %q %v", id, file, kubeContext, replace)
		}
		return failure
	}}
	in := RunInput{
		Flush:    FlushInput{Cloud: true, ProviderID: api.BYOK, Values: map[string]string{"cluster": "demo", "kubeconfig": path}},
		Generate: GenerateInput{Cloud: true, ImportClusterID: "mgmt-id"},
	}
	res, err := runner.Run(t.Context(), in, nil)
	if err != nil || res.Operator == nil || calls != 0 {
		t.Fatalf("preparing workspace: %v, target=%v, calls=%d", err, res.Operator, calls)
	}
	pm, err := manifest.FetchProject()
	if err != nil || pm.Context["kubeconfig"] != nil {
		t.Fatalf("Cloud BYOK should keep credentials out of workspace.yaml: %v", err)
	}
	deploy := DeployInput{Cloud: true, ImportClusterID: res.ImportClusterID, Operator: res.Operator,
		PromptCommit: true, CommitPrompt: func() string { t.Fatal("unexpected commit"); return "" }}
	if err := runner.Deploy(t.Context(), deploy, nil); !errors.Is(err, failure) || calls != 1 {
		t.Fatalf("operator error was lost: %v, calls=%d", err, calls)
	}
	in.SkipFlush, in.DryRun = true, true
	in.Flush.Values = nil
	res, err = runner.Run(t.Context(), in, nil)
	if err != nil || res.Operator != nil || calls != 1 {
		t.Fatalf("dry run: %v, target=%v, calls=%d", err, res.Operator, calls)
	}
	deploy.Operator = nil
	if err := runner.Deploy(t.Context(), deploy, nil); err == nil || calls != 1 {
		t.Fatalf("unexpected success without an operator target: %v, calls=%d", err, calls)
	}
	in.DryRun = false
	if _, err := runner.Run(t.Context(), in, nil); err == nil {
		t.Fatal("an existing workspace must require a local kubeconfig")
	}
}

func TestFlushWorkspaceRequiresValues(t *testing.T) {
	err := FlushWorkspace(context.Background(), FlushInput{ProviderID: "aws"})
	if err == nil || !strings.Contains(err.Error(), "survey values") {
		t.Fatalf("expected survey values error, got %v", err)
	}
}

func TestLiveRunnerRequiresQuotaReviewAndRecognizesResume(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	project := manifest.ProjectManifest{Provider: api.TEST, Region: "test-region", Cluster: "demo"}
	path := filepath.Join(dir, "workspace.yaml")
	if err := project.Write(path); err != nil {
		t.Fatal(err)
	}
	runner := LiveRunner{}
	if err := runner.Deploy(t.Context(), DeployInput{}, nil); err == nil || !strings.Contains(err.Error(), "check quotas") {
		t.Fatalf("expected the wizard to require a quota review, got %v", err)
	}
	project.Checkpoint = "init"
	if err := project.Write(path); err != nil {
		t.Fatal(err)
	}
	review, err := CheckQuotas(t.Context(), false)
	if err != nil || review.Skipped == "" || review.Region != project.Region {
		t.Fatalf("expected a resume review for the generated workspace, got %+v, %v", review, err)
	}
}

func TestFlushWorkspaceAWSWritesManifest(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	err := FlushWorkspace(context.Background(), FlushInput{
		ProviderID: api.ProviderAWS,
		Values:     map[string]string{"cluster": "demo", "region": "us-east-2"},
		AppDomain:  "apps.example.com",
		Cloud:      true,
	})
	if err != nil {
		t.Fatalf("FlushWorkspace: %v", err)
	}
	path := filepath.Join(dir, "workspace.yaml")
	pm, err := manifest.ReadProject(path)
	if err != nil {
		t.Fatalf("ReadProject: %v", err)
	}
	if pm.Cluster != "demo" || pm.Region != "us-east-2" || pm.Provider != api.ProviderAWS {
		t.Fatalf("manifest = %#v", pm)
	}
	if pm.AppDomain != "apps.example.com" {
		t.Fatalf("appDomain = %q", pm.AppDomain)
	}
	if !pm.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured")
	}
	if pm.Bucket == "" || pm.BucketPrefix != "demo" {
		t.Fatalf("bucket=%q prefix=%q", pm.Bucket, pm.BucketPrefix)
	}
	if !strings.HasPrefix(pm.Bucket, "plrl-cloud-demo-") {
		t.Fatalf("cloud bucket naming = %q", pm.Bucket)
	}
}

func TestFlushWorkspaceSelfHostedRequiresPrefix(t *testing.T) {
	err := FlushWorkspace(context.Background(), FlushInput{
		ProviderID: api.ProviderAWS,
		Values:     map[string]string{"cluster": "acme", "region": "eu-west-1"},
		Cloud:      false,
	})
	if err == nil || !strings.Contains(err.Error(), "bucket naming prefix") {
		t.Fatalf("expected prefix required, got %v", err)
	}
}

func TestFlushWorkspaceSelfHostedBucket(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	if err := FlushWorkspace(context.Background(), FlushInput{
		ProviderID:   api.ProviderAWS,
		Values:       map[string]string{"cluster": "acme", "region": "eu-west-1"},
		Cloud:        false,
		BucketPrefix: "acme",
		PluralDNS:    "acme.onplural.sh",
	}); err != nil {
		t.Fatalf("FlushWorkspace: %v", err)
	}
	pm, err := manifest.ReadProject(filepath.Join(dir, "workspace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if pm.Bucket != "acme-tf-state" || pm.BucketPrefix != "acme" {
		t.Fatalf("self-hosted bucket = %q prefix=%q", pm.Bucket, pm.BucketPrefix)
	}
	if pm.Network == nil || pm.Network.Subdomain != "acme.onplural.sh" || !pm.Network.PluralDns {
		t.Fatalf("network = %#v", pm.Network)
	}
}

func TestFlushWorkspacePersistsSkippedDomain(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	if err := FlushWorkspace(context.Background(), FlushInput{
		ProviderID: api.ProviderAWS,
		Values:     map[string]string{"cluster": "demo", "region": "us-east-2"},
		Cloud:      true,
	}); err != nil {
		t.Fatalf("FlushWorkspace: %v", err)
	}
	pm, err := manifest.ReadProject(filepath.Join(dir, "workspace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !pm.AppDomainConfigured {
		t.Fatal("expected AppDomainConfigured after skipped domain")
	}
	if pm.AppDomain != "" {
		t.Fatalf("appDomain = %q", pm.AppDomain)
	}
}

func TestFakeRunnerRecordsCloud(t *testing.T) {
	f := &fakeRunner{}
	in := RunInput{
		Flush:    FlushInput{ProviderID: "aws", Values: map[string]string{"cluster": "x", "region": "us-east-2"}, Cloud: true},
		Generate: GenerateInput{Cloud: true, CloudCluster: "demo-cloud", IgnorePreflights: true},
	}
	res, err := f.Run(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || !f.calls[0].Generate.Cloud || f.calls[0].Generate.CloudCluster != "demo-cloud" {
		t.Fatalf("calls = %#v", f.calls)
	}
	if res.ImportClusterID != "mgmt-id" {
		t.Fatalf("ImportClusterID = %q", res.ImportClusterID)
	}
	if err := f.Deploy(context.Background(), DeployInput{Cloud: true, ImportClusterID: res.ImportClusterID, CommitMsg: "init"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.deploys) != 1 || f.deploys[0].CommitMsg != "init" {
		t.Fatalf("deploys = %#v", f.deploys)
	}
	if err := f.Destroy(context.Background(), DestroyInput{Cloud: true}, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.destroys) != 1 || !f.destroys[0].Cloud {
		t.Fatalf("destroys = %#v", f.destroys)
	}
}

type fakeRunner struct {
	calls      []RunInput
	deploys    []DeployInput
	destroys   []DestroyInput
	progress   []string
	err        error
	deployErr  error
	destroyErr error
}

func (f *fakeRunner) Run(_ context.Context, in RunInput, progress ProgressFunc) (RunResult, error) {
	f.calls = append(f.calls, in)
	if progress != nil {
		progress("Writing workspace.yaml…")
		progress("Generating…")
		f.progress = append(f.progress, "Writing workspace.yaml…", "Generating…")
	}
	res := RunResult{}
	if in.Generate.Cloud {
		res.ImportClusterID = "mgmt-id"
	}
	return res, f.err
}

func (f *fakeRunner) Deploy(_ context.Context, in DeployInput, progress ProgressFunc) error {
	f.deploys = append(f.deploys, in)
	if progress != nil {
		progress("Deploying…")
	}
	return f.deployErr
}

func (f *fakeRunner) Destroy(_ context.Context, in DestroyInput, progress ProgressFunc) error {
	f.destroys = append(f.destroys, in)
	if progress != nil {
		progress("Destroying…")
	}
	return f.destroyErr
}
