package up

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	upbridge "github.com/pluralsh/plural-cli/pkg/bridge/up"
	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/provider"
	"github.com/pluralsh/plural-cli/tui/navigation"
	"github.com/pluralsh/plural-cli/tui/theme"
)

func (f fakeProber) Probe(_ context.Context, providerID string) (upbridge.ProbeResult, error) {
	if f.err != nil {
		return upbridge.ProbeResult{}, f.err
	}
	fields := upbridge.ProviderFormFields(providerID)
	for i := range fields {
		switch fields[i].Key {
		case "region":
			fields[i].Options = []string{"us-east-2", "eu-west-1", "ap-southeast-1"}
		case "location":
			fields[i].Options = []string{"eastus", "westeurope"}
		case "project":
			fields[i].Options = []string{"demo-project", "other-project"}
		case "resourceGroup":
			fields[i].Options = []string{"rg-demo", provider.CreateNewOption}
		case "storageAccount":
			fields[i].Options = []string{"stordemo", provider.CreateNewOption}
		}
	}
	return upbridge.ProbeResult{
		Summary: "fake credentials ok · account 123456789012",
		Fields:  fields,
	}, nil
}

func (fakeProber) FieldOptions(_ context.Context, _, fieldKey string, values map[string]string) ([]string, error) {
	if fieldKey == "region" && values["project"] != "" {
		return []string{"us-east1", "europe-west1"}, nil
	}
	return nil, nil
}

func (f fakeProber) Preflights(context.Context, string, map[string]string) error {
	return f.preflightErr
}

type fakeProber struct {
	err          error
	preflightErr error
}

func testModel(t *testing.T) Model {
	t.Helper()
	model := New(t.Context(), theme.New(colorprofile.ASCII), &fakeAppAccess{})
	model.prober = fakeProber{}
	setupStartup(t, &model)
	model.gitChecker = func() bool { return true }
	model.domainLoader = func() domainMsg { return domainMsg{text: true} }
	model.instanceLister = fakeInstanceLister{
		items: []upbridge.ConsoleInstance{
			{ID: "1", Name: "demo-cloud", URL: "https://demo.onplural.sh"},
			{ID: "2", Name: "other-cloud", URL: "https://other.onplural.sh"},
		},
	}
	model.priorConsole = func() (string, string) { return "", "" }
	model.saveConsole = func(url, token string) error { return nil }
	model.runner = &stubRunner{}
	model.scmSetup = func(string) (string, error) { return "demo-repo", nil }
	model.registerDomain = func(sub string) (string, error) {
		return upbridge.PluralDomain(sub), nil
	}
	model.hasWorkspace = func() bool { return false }
	model.ensureWorkspace = func(bool) error { return nil }
	model.persistAppDomain = func(string) error { return nil }
	model.exportDir = t.TempDir()
	return model
}

func testModelOutsideGit(t *testing.T, prober upbridge.Prober) Model {
	t.Helper()
	model := testModel(t)
	model.prober = prober
	model.gitChecker = func() bool { return false }
	model.instanceLister = fakeInstanceLister{items: []upbridge.ConsoleInstance{
		{ID: "1", Name: "demo-cloud", URL: "https://demo.onplural.sh"},
	}}
	return model
}

type fakeInstanceLister struct {
	items []upbridge.ConsoleInstance
	err   error
}

func (f fakeInstanceLister) List(context.Context) ([]upbridge.ConsoleInstance, error) {
	return f.items, f.err
}

type stubRunner struct {
	err       error
	deployErr error
	calls     []upbridge.RunInput
	deploys   []upbridge.DeployInput
}

func (s *stubRunner) Run(_ context.Context, in upbridge.RunInput, progress upbridge.ProgressFunc) (upbridge.RunResult, error) {
	s.calls = append(s.calls, in)
	if progress != nil {
		if in.SkipFlush {
			progress("Skipping workspace.yaml write (already initialized)…")
		} else {
			progress("Writing workspace.yaml…")
		}
		if in.Generate.Cloud {
			progress("Resolving management cluster (ImportCluster)…")
		}
		progress("Generating bootstrap / terraform…")
	}
	res := upbridge.RunResult{}
	if in.Generate.Cloud {
		res.ImportClusterID = "mgmt-test-id"
		if in.Flush.ProviderID == "byok" && !in.DryRun {
			res.Operator = &upbridge.OperatorTarget{Path: in.Flush.Values["kubeconfig"], Context: "reviewed-context"}
		}
	}
	return res, s.err
}

func (s *stubRunner) Deploy(_ context.Context, in upbridge.DeployInput, progress upbridge.ProgressFunc) error {
	s.deploys = append(s.deploys, in)
	if progress != nil {
		progress("Deploying management cluster…")
	}
	return s.deployErr
}

func (s *stubRunner) Destroy(_ context.Context, in upbridge.DestroyInput, progress upbridge.ProgressFunc) error {
	if progress != nil {
		progress("Destroying management cluster terraform…")
	}
	return nil
}

func drainRun(t *testing.T, model Model, _ tea.Cmd) Model {
	t.Helper()
	if model.mode != modeRunning {
		return model
	}
	msg := model.runCmd()()
	model, _ = model.Update(msg)
	return model
}

func drainDeploy(t *testing.T, model Model) Model {
	t.Helper()
	if model.mode != modeDeploying {
		return model
	}
	msg := model.deployCmd()()
	model, _ = model.Update(msg)
	return model
}

func drainInstances(t *testing.T, model Model) Model {
	t.Helper()
	if model.mode != modeLoadInstances {
		return model
	}
	msg := model.listInstancesCmd()()
	model, _ = model.Update(msg)
	return model
}

func finishCloudToProvider(t *testing.T, model Model) Model {
	t.Helper()
	model = drainInstances(t, model)
	if model.mode == modeSelectInstance {
		model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	if model.mode == modeConsoleLogin && !model.consoleTokenMode {
		model = startupKey(t, model, 'y')
	}
	if model.mode == modeConsoleLogin && model.consoleTokenMode {
		model.formInput.SetValue("test-token")
		model = startupKey(t, model, tea.KeyEnter)
	}
	if model.mode == modeIgnorePreflights {
		model = startupKey(t, model, 'i')
	}
	if model.mode != modeSelectProvider {
		t.Fatalf("expected provider select after cloud login, got %d err=%v", model.mode, model.err)
	}
	return model
}

func drainProbe(t *testing.T, model Model, _ tea.Cmd) Model {
	t.Helper()
	if model.mode != modeProbing {
		return model
	}
	msg := model.probeCmd()()
	model, _ = model.Update(msg)
	if model.mode == modeProbing {
		t.Fatalf("still probing after probeMsg: %#v", msg)
	}
	return model
}

func drainPreflight(t *testing.T, model Model) Model {
	t.Helper()
	if model.mode != modeRunPreflights {
		return model
	}
	msg := model.preflightCmd()()
	model, _ = model.Update(msg)
	return model
}

func drainDomain(t *testing.T, model Model) Model {
	t.Helper()
	if model.mode != modeAppDomain {
		return model
	}
	msg := model.loadDomainCmd()()
	model, _ = model.Update(msg)
	return model
}

func drainConfigure(t *testing.T, model Model) Model {
	t.Helper()
	if model.mode == modeBucketPrefix {
		model.formInput.SetValue("acme")
		model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	if model.mode == modePluralSubdomain {
		model.formInput.SetValue("acme")
		model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	return model
}

func drainSCM(t *testing.T, model Model, _ tea.Cmd) Model {
	t.Helper()
	if model.mode != modeSCMSetup {
		return model
	}
	msg := model.scmSetupCmdForTest()()
	model, _ = model.Update(msg)
	return model
}

// scmSetupCmdForTest rebuilds the stub Cmd when finish helpers lost the original.
func (m Model) scmSetupCmdForTest() tea.Cmd {
	setup := m.scmSetup
	if setup == nil {
		setup = func(string) (string, error) { return "demo-repo", nil }
	}
	return scmSetupCmd(m.scm.ID, setup, false)
}

func finishToSelected(t *testing.T, model Model) Model {
	t.Helper()
	model = drainPreflight(t, model)
	if model.mode == modeIgnoreContinue {
		model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	model = drainConfigure(t, model)
	if model.mode == modeSetupGit {
		model, _ = model.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	}
	if model.mode == modeSelectSCM {
		var cmd tea.Cmd
		model, cmd = model.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		model = drainSCM(t, model, cmd)
	}
	model = drainDomain(t, model)
	if model.mode == modeAppDomain {
		model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	if model.mode != modeSelected {
		t.Fatalf("expected selected, got %d err=%v", model.mode, model.err)
	}
	return model
}

func selectAWSForm(t *testing.T) Model {
	t.Helper()
	model := testModel(t)
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'i')
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	if model.mode != modeProviderForm || model.SelectedProvider() != "aws" {
		t.Fatalf("after aws probe = mode=%d provider=%q err=%v", model.mode, model.SelectedProvider(), model.err)
	}
	return model
}

func TestSelfHostedProviderFormFlow(t *testing.T) {
	model := testModel(t)
	if model.mode != modeSelectFlow {
		t.Fatalf("mode = %d", model.mode)
	}

	model = chooseMode(t, model, 's')
	if model.mode != modeIgnorePreflights || model.SelectedFlow() != "self-hosted" {
		t.Fatalf("after self-hosted = mode=%d flow=%q", model.mode, model.SelectedFlow())
	}

	model = startupKey(t, model, 'i')
	if model.mode != modeSelectProvider || !model.IgnorePreflights() {
		t.Fatalf("after ignore = mode=%d ignore=%v", model.mode, model.IgnorePreflights())
	}

	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if model.mode != modeProbing {
		t.Fatalf("expected probing, got %d", model.mode)
	}
	model = drainProbe(t, model, cmd)
	if model.mode != modeProviderForm || model.SelectedProvider() != "aws" {
		t.Fatalf("after aws = mode=%d provider=%q", model.mode, model.SelectedProvider())
	}
	if model.credSummary == "" {
		t.Fatal("expected credential summary")
	}
	if model.formValues["region"] != "us-east-2" {
		t.Fatalf("default region = %q", model.formValues["region"])
	}
	// cluster is text; region is select
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // save cluster → region select
	if !model.currentIsSelect() {
		t.Fatalf("expected region select, field=%q", model.currentFieldKey())
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // pick us-east-2 → git/domain
	model = finishToSelected(t, model)
	view := model.View(80, 28)
	if !strings.Contains(view, "demo") || !strings.Contains(view, "--ignore-preflights") {
		t.Fatalf("plan view:\n%s", view)
	}
	if !strings.Contains(view, "fake credentials") {
		t.Fatalf("plan missing creds:\n%s", view)
	}

	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeAppDomain {
		t.Fatalf("esc to domain = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modePluralSubdomain {
		t.Fatalf("esc to plural dns = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeBucketPrefix {
		t.Fatalf("esc to bucket = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeProviderForm {
		t.Fatalf("esc to form = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeSelectProvider {
		t.Fatalf("esc to providers = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeIgnorePreflights {
		t.Fatalf("esc to preflights = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeSignIn {
		t.Fatalf("esc to sign-in = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeSelectFlow {
		t.Fatalf("esc to flows = %d", model.mode)
	}
	_, cmd = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if cmd == nil || cmd() != (navigation.NavigateMsg{Route: navigation.Welcome}) {
		t.Fatalf("expected welcome navigation")
	}
}

func TestProbeFailureBlocksWithoutIgnore(t *testing.T) {
	model := testModelOutsideGit(t, fakeProber{err: context.DeadlineExceeded})
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'r') // run checks
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	if model.mode != modeSelectProvider || model.err == nil {
		t.Fatalf("expected provider list with error, mode=%d err=%v", model.mode, model.err)
	}
}

func TestIgnoreStillRequiresProviderCredentials(t *testing.T) {
	for _, test := range []struct {
		key  rune
		hint string
	}{{'a', "aws sso login"}, {'z', "az login"}, {'g', "gcloud auth application-default login"}} {
		t.Run(test.hint, func(t *testing.T) {
			model := testModelOutsideGit(t, fakeProber{err: context.DeadlineExceeded})
			model = chooseMode(t, model, 's')
			model = startupKey(t, model, 'i')
			model, cmd := model.Update(tea.KeyPressMsg{Code: test.key, Text: string(test.key)})
			model = drainProbe(t, model, cmd)
			if model.mode != modeSelectProvider || !strings.Contains(model.View(80, 24), test.hint) {
				t.Fatalf("missing recovery at provider selection: %s", model.View(80, 24))
			}
			model.prober = fakeProber{}
			model, cmd = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			model = drainProbe(t, model, cmd)
			if model.mode != modeProviderForm {
				t.Fatalf("retry failed: %v", model.err)
			}
		})
	}
}

func TestPreflightFailureContinuesWithIgnore(t *testing.T) {
	model := testModel(t)
	model.prober = fakeProber{preflightErr: context.DeadlineExceeded}
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'i')
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeRunPreflights {
		t.Fatalf("expected run preflights, got %d", model.mode)
	}
	model = drainPreflight(t, model)
	if model.mode != modeIgnoreContinue || model.probeWarn == "" {
		t.Fatalf("expected ignore-continue after preflight fail, mode=%d warn=%q", model.mode, model.probeWarn)
	}
	if model.formValues["cluster"] != "demo" {
		t.Fatal("should keep form values when preflights fail with ignore")
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeBucketPrefix {
		t.Fatalf("expected bucket naming after enter, got %d", model.mode)
	}
	model = finishToSelected(t, model)
}

func TestPreflightFailureBlocksWithoutIgnore(t *testing.T) {
	model := testModel(t)
	model.prober = fakeProber{preflightErr: context.DeadlineExceeded}
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'r')
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainPreflight(t, model)
	if model.mode != modeProviderForm || model.err == nil {
		t.Fatalf("expected form with error, mode=%d err=%v", model.mode, model.err)
	}
}

func TestCloudLoadsInstancesAfterSignIn(t *testing.T) {
	model := chooseMode(t, testModel(t), 'c')
	if model.mode != modeLoadInstances || !model.Cloud() {
		t.Fatalf("cloud = mode=%d", model.mode)
	}
	model = drainInstances(t, model)
	if model.mode != modeSelectInstance {
		t.Fatalf("expected instance select, got %d err=%v", model.mode, model.err)
	}
	if !strings.Contains(model.View(80, 24), "demo-cloud") {
		t.Fatalf("missing instance:\n%s", model.View(80, 24))
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeSignIn {
		t.Fatalf("esc = %d", model.mode)
	}
}

func TestCloudPicksInstanceThenProvider(t *testing.T) {
	model := testModel(t)
	model.priorConsole = func() (string, string) {
		return "https://demo.onplural.sh", "existing-token"
	}
	model = chooseMode(t, model, 'c')
	model = drainInstances(t, model)
	if model.mode != modeSelectInstance {
		t.Fatalf("select instance = %d", model.mode)
	}
	// default cursor should prefer prior hostname match (demo-cloud)
	if model.cursor != 0 {
		t.Fatalf("default cursor = %d", model.cursor)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeConsoleLogin || model.consoleTokenMode {
		t.Fatalf("expected use-existing Affirm, mode=%d token=%v", model.mode, model.consoleTokenMode)
	}
	model = startupKey(t, model, 'y')
	if model.mode != modeIgnorePreflights {
		t.Fatalf("expected checks after Console login, got %d", model.mode)
	}
	model = startupKey(t, model, 'r')
	if model.mode != modeSelectProvider || model.cloudInstance.Name != "demo-cloud" {
		t.Fatalf("after login = mode=%d inst=%q err=%v", model.mode, model.cloudInstance.Name, model.err)
	}
}

func TestCloudSingleInstanceAutoSelects(t *testing.T) {
	model := testModel(t)
	model.instanceLister = fakeInstanceLister{items: []upbridge.ConsoleInstance{
		{ID: "1", Name: "only", URL: "https://only.onplural.sh"},
	}}
	model = chooseMode(t, model, 'c')
	model = drainInstances(t, model)
	if model.mode != modeConsoleLogin || model.cloudInstance.Name != "only" {
		t.Fatalf("auto-select = mode=%d inst=%q err=%v", model.mode, model.cloudInstance.Name, model.err)
	}
}

func TestCloudEmptyInstancesErrors(t *testing.T) {
	model := testModel(t)
	model.instanceLister = fakeInstanceLister{}
	model = chooseMode(t, model, 'c')
	model = drainInstances(t, model)
	if model.mode != modeSignIn || model.err == nil || !strings.Contains(model.View(80, 24), "No Console instances") {
		t.Fatalf("expected visible Console error, mode=%d err=%v", model.mode, model.err)
	}
}

func TestCloudSkipsDeployAffirm(t *testing.T) {
	model := testModel(t)
	model.priorConsole = func() (string, string) {
		return "https://demo.onplural.sh", "tok"
	}
	model = chooseMode(t, model, 'c')
	model = finishCloudToProvider(t, model)
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	if model.mode != modeSelected {
		t.Fatalf("expected plan, got %d", model.mode)
	}
	view := model.View(100, 30)
	if !strings.Contains(view, "demo-cloud") || !strings.Contains(view, "plural up --cloud") {
		t.Fatalf("plan:\n%s", view)
	}
	// Esc from Plan goes back to the domain screen.
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeAppDomain {
		t.Fatalf("esc from cloud plan = %d", model.mode)
	}
}

func TestDryRunGoesToProvider(t *testing.T) {
	model := testModel(t)
	model = chooseMode(t, model, 'd')
	if model.mode != modeSelectProvider || model.SelectedFlow() != "dry-run" || !model.DryRun() {
		t.Fatalf("after dry-run = mode=%d flow=%q dry=%v", model.mode, model.SelectedFlow(), model.DryRun())
	}
	model = startupKey(t, model, tea.KeyEsc)
	if model.mode != modeSignIn {
		t.Fatal("dry-run should return to sign-in without asking for preflights")
	}
}

func TestDryRunSkipsDomainAffirmAndStopsAfterGenerate(t *testing.T) {
	model := testModel(t)
	model.registerDomain = func(string) (string, error) {
		t.Fatal("dry run must not register DNS")
		return "", nil
	}
	model = chooseMode(t, model, 'd')
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	if model.mode != modeSelected || !model.DryRun() {
		t.Fatalf("plan = mode=%d dry=%v", model.mode, model.DryRun())
	}
	if strings.Contains(model.View(80, 24), "App domain") {
		t.Fatal("dry-run plan should omit app domain")
	}
	if !strings.Contains(model.View(80, 24), "without deploying") {
		t.Fatalf("plan should explain that dry-run does not deploy:\n%s", model.View(80, 24))
	}
	runner := model.runner.(*stubRunner)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	if model.mode != modeDone || model.runErr != nil {
		t.Fatalf("done = mode=%d err=%v", model.mode, model.runErr)
	}
	if len(runner.calls) != 1 || !runner.calls[0].Generate.IgnorePreflights {
		t.Fatalf("run = %#v", runner.calls)
	}
	if !strings.Contains(model.View(80, 24), "finished without deploying") {
		t.Fatalf("done view:\n%s", model.View(80, 24))
	}
	// Enter must not start Deploy on dry-run.
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeDone || len(runner.deploys) != 0 {
		t.Fatalf("dry-run must not deploy: mode=%d deploys=%d", model.mode, len(runner.deploys))
	}
}

func TestCloudBYOKOperatorConsentAndErrors(t *testing.T) {
	m := testModel(t)
	m.flow = upbridge.Flow{Cloud: true}
	m.provider = upbridge.Provider{ID: "byok"}
	m.formValues = map[string]string{"cluster": "demo", "kubeconfig": "/local/kubeconfig"}
	m.mode = modeSelected
	m.exportDir = t.TempDir()
	runner := m.runner.(*stubRunner)
	m, cmd := quotaKey(m, tea.KeyEnter)
	m = drainRun(t, m, cmd)
	view := m.View(80, 24)
	if !strings.Contains(view, "reviewed-context") || !strings.Contains(view, "install the deployment operator") || len(runner.deploys) != 0 {
		t.Fatal(view)
	}
	runner.deployErr = console.ErrOperatorExists
	m, _ = quotaKey(m, tea.KeyEnter)
	m = drainDeploy(t, m)
	if m.mode != modeAffirmDeploy || m.cursor != 1 || len(runner.deploys) != 1 || runner.deploys[0].ReplaceOperator {
		t.Fatal(m.View(80, 24))
	}
	if !strings.Contains(m.View(80, 24), "Replace deployment operator?") {
		t.Fatal(m.View(80, 24))
	}
	m, _ = quotaKey(m, tea.KeyEnter)
	if m.mode != modeDone || len(runner.deploys) != 1 {
		t.Fatal("default choice must keep the existing operator")
	}
	m, _ = quotaKey(m, tea.KeyEnter)
	m = drainDeploy(t, m)
	m, _ = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	runner.deployErr = fmt.Errorf("installation denied")
	m = drainDeploy(t, m)
	view = m.View(80, 24)
	if len(runner.deploys) != 3 || !runner.deploys[2].ReplaceOperator || runner.deploys[2].Operator != m.operator || runner.deploys[2].ImportClusterID != "mgmt-test-id" {
		t.Fatal("the confirmed replacement must use the reviewed target")
	}
	if !strings.Contains(view, "installation denied") || strings.Contains(view, "operator installed") {
		t.Fatal(view)
	}
	m, _ = quotaKey(m, tea.KeyEsc)
	m, _ = quotaKey(m, tea.KeyEnter)
	runner.deployErr = nil
	m = drainDeploy(t, m)
	view = m.View(80, 24)
	if runner.deploys[3].ReplaceOperator || !strings.Contains(view, "Deployment operator installed") || !strings.Contains(view, "plrl-deploy-operator/stacks") {
		t.Fatal(view)
	}
}

func TestExistingCloudBYOKRequiresLocalConfigUnlessDryRun(t *testing.T) {
	for _, dry := range []bool{false, true} {
		m := testModel(t)
		m.flow = upbridge.Flow{Cloud: true, DryRun: dry}
		m.loadWorkspace = func() (upbridge.ExistingWorkspace, error) {
			return upbridge.ExistingWorkspace{ProviderID: "byok", Cluster: "demo", AppDomainConfigured: true}, nil
		}
		m.ensureWorkspace = func(dryRun bool) error {
			if dryRun != dry {
				t.Fatal("lost dry-run flag when checking workspace DNS")
			}
			return nil
		}
		m, _ = m.beginAlreadyInit()
		m, _ = quotaKey(m, tea.KeyEnter)
		m, _ = m.Update(m.ensureInitCmd()())
		if !dry {
			if m.mode != modeProviderForm || m.currentFieldKey() != "kubeconfig" {
				t.Fatal(m.View(80, 24))
			}
			continue
		}
		if m.mode != modeSelected {
			t.Fatal(m.View(80, 24))
		}
		m, cmd := quotaKey(m, tea.KeyEnter)
		m = drainRun(t, m, cmd)
		m, cmd = quotaKey(m, tea.KeyEnter)
		if cmd != nil || m.mode != modeDone || m.operator != nil || len(m.runner.(*stubRunner).deploys) > 0 {
			t.Fatal("Cloud BYOK dry run must stop before installation")
		}
	}
}

func TestCloudDryRunLoadsInstancesThenProvider(t *testing.T) {
	model := testModel(t)
	model.priorConsole = func() (string, string) {
		return "https://demo.onplural.sh", "existing-token"
	}
	model.instanceLister = fakeInstanceLister{items: []upbridge.ConsoleInstance{
		{ID: "1", Name: "demo-cloud", URL: "https://demo.onplural.sh"},
		{ID: "2", Name: "other-cloud", URL: "https://other.onplural.sh"},
	}}
	model = chooseMode(t, model, 'x')
	if model.SelectedFlow() != "cloud-dry-run" || !model.Cloud() || !model.DryRun() {
		t.Fatalf("flow=%q cloud=%v dry=%v", model.SelectedFlow(), model.Cloud(), model.DryRun())
	}
	model = drainInstances(t, model)
	if model.mode != modeSelectInstance {
		t.Fatalf("expected instance select, got %d err=%v", model.mode, model.err)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeConsoleLogin || model.consoleTokenMode {
		t.Fatalf("expected use-existing Affirm, mode=%d token=%v", model.mode, model.consoleTokenMode)
	}
	model = startupKey(t, model, 'y')
	if model.mode != modeSelectProvider || !model.DryRun() || model.cloudInstance.Name != "demo-cloud" {
		t.Fatalf("after login = mode=%d dry=%v inst=%q err=%v", model.mode, model.DryRun(), model.cloudInstance.Name, model.err)
	}
}

func TestPlanEnterRunsGenerate(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	runner := model.runner.(*stubRunner)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeRunning {
		t.Fatalf("expected running, got %d err=%v", model.mode, model.err)
	}
	model = drainRun(t, model, nil)
	if model.mode != modeDone || model.runErr != nil {
		t.Fatalf("done = mode=%d err=%v", model.mode, model.runErr)
	}
	if len(runner.calls) != 1 || runner.calls[0].Flush.Values["cluster"] != "demo" {
		t.Fatalf("runner calls = %#v", runner.calls)
	}
	flush := runner.calls[0].Flush
	if flush.BucketPrefix != "acme" || flush.PluralDNS != "acme.onplural.sh" || flush.Cloud {
		t.Fatalf("self-hosted flush = %#v", flush)
	}
	if !strings.Contains(model.View(80, 24), "Finished generating") {
		t.Fatalf("done view:\n%s", model.View(80, 24))
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeSelected {
		t.Fatalf("esc to plan = %d", model.mode)
	}
}

func TestPlanEnterWithoutFormValuesBlocked(t *testing.T) {
	model := testModel(t)
	model.mode = modeSelected
	model.flow = model.flows[0]
	model.provider = model.providers[0]
	model.formValues = nil
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeSelected || model.err == nil {
		t.Fatalf("expected stay on plan with error, mode=%d err=%v", model.mode, model.err)
	}
}

func TestPlanRunErrorShowsDone(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	model.runner = &stubRunner{err: context.DeadlineExceeded}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	if model.mode != modeDone || model.runErr == nil {
		t.Fatalf("expected failed done, mode=%d err=%v", model.mode, model.runErr)
	}
	if !strings.Contains(model.View(80, 24), "Generate failed") {
		t.Fatalf("view:\n%s", model.View(80, 24))
	}
	if model.logExportPath == "" {
		t.Fatal("expected auto-export on generate error")
	}
}

func TestCloudPlanRunPassesCloudFlags(t *testing.T) {
	model := testModel(t)
	model.priorConsole = func() (string, string) {
		return "https://demo.onplural.sh", "tok"
	}
	model = chooseMode(t, model, 'c')
	model = finishCloudToProvider(t, model)
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	runner := model.runner.(*stubRunner)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	if model.mode != modeDone || len(runner.calls) != 1 {
		t.Fatalf("mode=%d calls=%d", model.mode, len(runner.calls))
	}
	call := runner.calls[0]
	if !call.Flush.Cloud || !call.Generate.Cloud || call.Generate.CloudCluster != "demo-cloud" {
		t.Fatalf("cloud run input = %#v", call)
	}
	if model.importClusterID != "mgmt-test-id" {
		t.Fatalf("importClusterID = %q", model.importClusterID)
	}
}

func TestDeployAfterGenerate(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	runner := model.runner.(*stubRunner)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	if model.mode != modeDone {
		t.Fatalf("after generate = %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeAffirmDeploy || len(runner.deploys) != 0 {
		t.Fatalf("expected post-generation confirmation before deploy, got %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if model.mode != modeDeploying {
		t.Fatalf("expected deploying (commit is mid-Deploy), got %d", model.mode)
	}
	model = drainDeploy(t, model)
	if model.mode != modeComplete || model.deployErr != nil {
		t.Fatalf("complete = mode=%d err=%v", model.mode, model.deployErr)
	}
	if len(runner.deploys) != 1 {
		t.Fatalf("deploys = %#v", runner.deploys)
	}
	if runner.deploys[0].PromptCommit {
		t.Fatal("stub path should not prompt commit")
	}
	if !strings.Contains(model.View(80, 24), "Finished setting up") {
		t.Fatalf("view:\n%s", model.View(80, 24))
	}
}

func TestDeployErrorShowsComplete(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	model.runner = &stubRunner{deployErr: context.DeadlineExceeded}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // review deployment
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // confirm deployment
	model = drainDeploy(t, model)
	if model.mode != modeComplete || model.deployErr == nil {
		t.Fatalf("expected deploy failure, mode=%d err=%v", model.mode, model.deployErr)
	}
	if !strings.Contains(model.View(80, 24), "Deploy failed") {
		t.Fatalf("view:\n%s", model.View(80, 24))
	}
	if model.logExportPath == "" {
		t.Fatal("expected auto-export on deploy error")
	}
	// Stay on complete until esc so logs remain reviewable.
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeComplete {
		t.Fatalf("enter must not leave failed complete, mode=%d", model.mode)
	}
}

func TestHomeAvailabilityDuringUp(t *testing.T) {
	m := testModel(t)
	for _, step := range []mode{modeRunning, modeEnsuringInit, modeSCMSetup, modeDeploying, modeDeployCommit} {
		m.mode = step
		if m.CanGoHome() || !strings.Contains(m.View(80, 24), "ctrl+g locked") {
			t.Errorf("home must stay locked during step %d", step)
		}
	}
	for _, step := range []mode{modeDone, modeAffirmDeploy, modeComplete} {
		m.mode = step
		if !m.CanGoHome() || !strings.Contains(m.View(80, 24), "ctrl+g home") {
			t.Errorf("home must be available at step %d", step)
		}
	}
}

func TestHomeReleasesUpChecksAndProfile(t *testing.T) {
	m := testModel(t)
	restored := false
	m.start.restore = func() { restored = true }
	login := m.start.begin(t.Context(), "test login")
	quota, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.quota.pending, m.quota.cancel = quota, cancel
	m.mode = modeQuotaCheck
	m = m.Reset()
	if !restored || login.Err() == nil || quota.Err() == nil || m.mode != modeSelectFlow {
		t.Fatal("reset did not release all pending checks and the temporary profile")
	}
}

func TestHomeDiscardsLateProviderResults(t *testing.T) {
	m := testModel(t)
	probe := m.probeCmd()
	check := m.providerCheck(func(ctx context.Context) tea.Msg {
		m = m.Reset()
		if ctx.Err() == nil || m.checks.Err() != nil {
			t.Fatal("only the previous wizard's checks should be cancelled")
		}
		return optionsMsg{fieldKey: "region"}
	})
	if check() != nil || probe() != nil {
		t.Fatal("provider check from the previous wizard returned a message")
	}
}

func TestFullOperationErrorIsScrollable(t *testing.T) {
	for _, stage := range []mode{modeDone, modeComplete} {
		for _, size := range [][2]int{{80, 24}, {131, 35}} {
			m := testModel(t)
			m.viewW, m.viewH = size[0], size[1]
			m.mode, m.opLogFollow = stage, true
			m.opLog = []string{"earlier output"}
			err := fmt.Errorf("git push failed\n%sremote: error: File %s exceeds the file size limit\nremote: error: GH001: Large files detected\nlast diagnostic",
				strings.Repeat("remote: warning: large file\n", 35), strings.Repeat("terraform/", 20))
			if stage == modeComplete {
				m.deployErr = err
			} else {
				m.runErr = err
			}
			check := func(want string) {
				t.Helper()
				view := ansi.Strip(m.View(m.viewW, m.viewH))
				if !strings.Contains(view, want) || lipgloss.Height(view) > m.viewH || lipgloss.Width(view) > m.viewW {
					t.Fatalf("expected %q in %dx%d view:\n%s", want, m.viewW, m.viewH, view)
				}
			}
			check("last diagnostic")
			check("GH001: Large files detected")
			m, _ = quotaKey(m, tea.KeyPgUp)
			check("remote: warning")
			m, _ = quotaKey(m, tea.KeyHome)
			check("earlier output")
			check("git push failed")
			m, _ = quotaKey(m, tea.KeyEnd)
			check("last diagnostic")
		}
	}
}

func TestOperationErrorWithoutStreamOutput(t *testing.T) {
	m := testModel(t)
	m.mode, m.opLogFollow = modeComplete, true
	m.deployErr = fmt.Errorf("first diagnostic\nsecond diagnostic")
	view := m.View(80, 24)
	if !strings.Contains(view, "first diagnostic") || !strings.Contains(view, "second diagnostic") || strings.Contains(view, "Waiting for output") {
		t.Fatal(view)
	}
}

func TestOpLogScrollOnDone(t *testing.T) {
	model := testModel(t)
	model.mode = modeDone
	model.viewH = 24
	model.opLogFollow = true
	for i := 0; i < 40; i++ {
		model.opLog = append(model.opLog, fmt.Sprintf("line-%02d", i))
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	if model.opLogFollow || model.opLogY != 0 {
		t.Fatalf("home: follow=%v y=%d", model.opLogFollow, model.opLogY)
	}
	if start := model.opLogStart(12, 40); start != 0 {
		t.Fatalf("home start=%d", start)
	}
	before := model.opLogY
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if model.opLogY <= before {
		t.Fatalf("pgdown should advance y: before=%d after=%d", before, model.opLogY)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	if !model.opLogFollow {
		t.Fatal("end should follow")
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if model.opLogFollow {
		t.Fatal("up should stop follow")
	}
	view := model.View(80, 24)
	if !strings.Contains(view, "line-") {
		t.Fatalf("expected scrollable logs in view:\n%s", view)
	}
}

func TestDoneKeepsLogsUntilContinue(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = finishToSelected(t, model)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	if model.mode != modeDone {
		t.Fatalf("mode=%d", model.mode)
	}
	model.opLog = []string{"alpha-log", "beta-log", "gamma-log"}
	view := model.View(80, 24)
	if !strings.Contains(view, "Finished generating") || !strings.Contains(view, "alpha-log") {
		t.Fatalf("done should keep logs visible:\n%s", view)
	}
	// Arrow scroll must not advance to Deploy.
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if model.mode != modeDone {
		t.Fatalf("scroll left mode=%d", model.mode)
	}
	for _, key := range []tea.KeyPressMsg{{Code: 'n', Text: "n"}, {Code: tea.KeyEsc}} {
		model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if model.mode != modeAffirmDeploy || !strings.Contains(model.View(80, 24), "Confirm deployment") {
			t.Fatalf("expected confirmation after generation:\n%s", model.View(80, 24))
		}
		model, _ = model.Update(key)
		if model.mode != modeDone || !strings.Contains(model.View(80, 24), "alpha-log") {
			t.Fatalf("declining lost generation logs:\n%s", model.View(80, 24))
		}
	}
	runner := model.runner.(*stubRunner)
	if len(runner.calls) != 1 || len(runner.deploys) != 0 {
		t.Fatal("declining should neither regenerate nor deploy")
	}
}

func TestOpLogLinesUsePanelWidth(t *testing.T) {
	model := testModel(t)
	model.mode = modeDone
	long := strings.Repeat("abcdefghij", 20)
	model.opLog = []string{long}
	view := ansi.Strip(model.View(160, 24))
	if !strings.Contains(view, strings.Repeat("abcdefghij", 12)) {
		t.Fatalf("expected wrapped log to keep the start of the line, got:\n%s", view)
	}
	if !strings.Contains(view, long[len(long)-40:]) {
		t.Fatalf("expected long log line to wrap instead of truncate, got:\n%s", view)
	}
}

func TestProviderFormValidation(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("this-name-is-way-too-long")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeProviderForm || model.err == nil {
		t.Fatalf("expected validation error, mode=%d err=%v", model.mode, model.err)
	}
}

func TestFormThenGitAffirmOutsideRepo(t *testing.T) {
	model := testModelOutsideGit(t, fakeProber{})
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'r')
	model, cmd := model.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	model = drainProbe(t, model, cmd)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainPreflight(t, model)
	if model.mode != modeBucketPrefix {
		t.Fatalf("expected bucket prefix after form, got %d", model.mode)
	}
	model = drainConfigure(t, model)
	if model.mode != modeSetupGit {
		t.Fatalf("expected git affirm after configure, got %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if model.mode != modeSelectSCM {
		t.Fatalf("expected scm select, got %d", model.mode)
	}
	model, cmd = model.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if model.mode != modeSCMSetup {
		t.Fatalf("expected scm setup, got %d", model.mode)
	}
	model = drainSCM(t, model, cmd)
	if model.err != nil {
		t.Fatalf("scm setup: %v", model.err)
	}
	if model.scmRepo != "demo-repo" {
		t.Fatalf("scmRepo = %q", model.scmRepo)
	}
}

func TestConfigureValidation(t *testing.T) {
	model := selectAWSForm(t)
	model.formInput.SetValue("demo")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainPreflight(t, model)
	if model.mode != modeBucketPrefix {
		t.Fatalf("mode = %d", model.mode)
	}
	model.formInput.SetValue("BAD")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeBucketPrefix || model.err == nil {
		t.Fatalf("expected bucket validation, mode=%d err=%v", model.mode, model.err)
	}
}

func TestAlreadyInitializedSkipsProvider(t *testing.T) {
	model := testModel(t)
	model.hasWorkspace = func() bool { return true }
	model.loadWorkspace = func() (upbridge.ExistingWorkspace, error) {
		return upbridge.ExistingWorkspace{
			ProviderID:   "aws",
			Cluster:      "demo",
			Region:       "us-east-2",
			BucketPrefix: "acme",
			PluralDNS:    "acme.onplural.sh",
		}, nil
	}
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'i')
	if model.mode != modeAlreadyInit || !model.alreadyInit {
		t.Fatalf("expected already-init, mode=%d init=%v err=%v", model.mode, model.alreadyInit, model.err)
	}
	if model.provider.ID != "aws" || model.formValues["cluster"] != "demo" {
		t.Fatalf("provider=%q values=%v", model.provider.ID, model.formValues)
	}
	if !strings.Contains(model.View(80, 24), "reuse the provider and cluster settings") {
		t.Fatalf("view:\n%s", model.View(80, 24))
	}

	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeEnsuringInit {
		t.Fatalf("expected ensuring, got %d", model.mode)
	}
	model, _ = model.Update(ensureInitMsg{})
	model = drainDomain(t, model)
	if model.mode != modeAppDomain {
		t.Fatalf("expected app domain after ensure, got %d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.mode != modeSelected {
		t.Fatalf("expected plan, got %d", model.mode)
	}

	runner := model.runner.(*stubRunner)
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model = drainRun(t, model, nil)
	if model.mode != modeDone || len(runner.calls) != 1 {
		t.Fatalf("done = mode=%d calls=%d", model.mode, len(runner.calls))
	}
	if !runner.calls[0].SkipFlush {
		t.Fatalf("expected SkipFlush, got %#v", runner.calls[0])
	}
}

func TestAlreadyInitializedSkipsAppDomain(t *testing.T) {
	model := testModel(t)
	model.hasWorkspace = func() bool { return true }
	model.loadWorkspace = func() (upbridge.ExistingWorkspace, error) {
		return upbridge.ExistingWorkspace{
			ProviderID:          "aws",
			Cluster:             "demo",
			Region:              "us-east-2",
			BucketPrefix:        "acme",
			PluralDNS:           "acme.onplural.sh",
			AppDomain:           "apps.example.com",
			AppDomainConfigured: true,
		}, nil
	}
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'i')
	if model.mode != modeAlreadyInit {
		t.Fatalf("expected already-init, mode=%d", model.mode)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(ensureInitMsg{})
	if model.mode != modeSelected {
		t.Fatalf("expected plan after skipping domain, got %d appDomain=%q", model.mode, model.appDomain)
	}
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if model.mode != modeAlreadyInit {
		t.Fatalf("back from plan should skip the saved domain, got %d", model.mode)
	}
	if model.appDomain != "apps.example.com" {
		t.Fatalf("appDomain = %q", model.appDomain)
	}
}

func TestAlreadyInitPersistsAppDomainOnConfirm(t *testing.T) {
	var persisted string
	model := testModel(t)
	model.hasWorkspace = func() bool { return true }
	model.loadWorkspace = func() (upbridge.ExistingWorkspace, error) {
		return upbridge.ExistingWorkspace{
			ProviderID:   "aws",
			Cluster:      "demo",
			Region:       "us-east-2",
			BucketPrefix: "acme",
			PluralDNS:    "acme.onplural.sh",
		}, nil
	}
	model.persistAppDomain = func(domain string) error {
		persisted = domain
		return nil
	}
	model = chooseMode(t, model, 's')
	model = startupKey(t, model, 'i')
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	model, _ = model.Update(ensureInitMsg{})
	model = drainDomain(t, model)
	if model.mode != modeAppDomain {
		t.Fatalf("expected app domain, got %d", model.mode)
	}
	model.formInput.SetValue("apps.example.com")
	model, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if persisted != "apps.example.com" {
		t.Fatalf("persisted = %q", persisted)
	}
	if !model.appDomainConfigured {
		t.Fatal("expected appDomainConfigured")
	}
	if model.mode != modeSelected {
		t.Fatalf("expected plan after saving domain, got %d", model.mode)
	}
}

func goldenModels(t *testing.T) (flow, ignore, provider, form, selected, git, scm Model) {
	t.Helper()
	flow = testModel(t)
	ignore = flow
	ignore.mode = modeIgnorePreflights
	ignore.flow = ignore.flows[0]
	provider = ignore
	provider.mode = modeSelectProvider
	form, cmd := provider.beginProviderForm(provider.providers[0])
	form = drainProbe(t, form, cmd)
	form.formValues["cluster"] = "demo"
	form.applyLoadFormField()
	selected = form
	selected.mode = modeSelected
	selected.ignorePreflights = true
	selected.inGitRepo = true
	selected.appDomain = ""
	selected.formValues = map[string]string{"cluster": "demo", "region": "us-east-2"}
	git = flow
	git.mode = modeSetupGit
	git.flow = git.flows[0]
	git.provider = git.providers[0]
	git.ignorePreflights = true
	git.probeWarn = "AWS credentials: failed"
	git.cursor = 0
	scm = git
	scm.mode = modeSelectSCM
	scm.probeWarn = ""
	return
}

func TestUpGoldens(t *testing.T) {
	flowModel, ignoreModel, providerModel, formModel, selected, gitModel, scmModel := goldenModels(t)

	for _, tc := range []struct {
		name   string
		model  Model
		width  int
		height int
	}{
		{"flow-80", flowModel, 80, 24},
		{"flow-120", flowModel, 120, 30},
		{"ignore-80", ignoreModel, 80, 24},
		{"ignore-120", ignoreModel, 120, 30},
		{"quota-80", quotaGolden(t), 80, 24},
		{"quota-120", quotaGolden(t), 120, 30},
		{"provider-80", providerModel, 80, 24},
		{"provider-120", providerModel, 120, 30},
		{"form-80", formModel, 80, 24},
		{"form-120", formModel, 120, 30},
		{"selected-80", selected, 80, 24},
		{"selected-120", selected, 120, 30},
		{"git-80", gitModel, 80, 28},
		{"git-120", gitModel, 120, 30},
		{"scm-80", scmModel, 80, 24},
		{"scm-120", scmModel, 120, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeView(tc.model.View(tc.width, tc.height))
			golden := filepath.Join("testdata", "up-"+tc.name+".golden")
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read golden: %v\nactual:\n%s", err, got)
			}
			if got != strings.TrimSuffix(string(want), "\n") {
				t.Fatalf("view changed\nwant:\n%s\n\ngot:\n%s", want, got)
			}
			lines := strings.Split(got, "\n")
			if len(lines) != tc.height {
				t.Fatalf("height = %d, want %d", len(lines), tc.height)
			}
			for _, line := range lines {
				if w := lipgloss.Width(line); w > tc.width {
					t.Fatalf("line width %d > %d: %q", w, tc.width, line)
				}
			}
		})
	}
}

func TestWriteUpGoldens(t *testing.T) {
	if os.Getenv("UPDATE_GOLDEN") == "" {
		t.Skip("set UPDATE_GOLDEN=1 to refresh fixtures")
	}
	flowModel, ignoreModel, providerModel, formModel, selected, gitModel, scmModel := goldenModels(t)
	_ = os.MkdirAll("testdata", 0o755)
	for _, tc := range []struct {
		name   string
		model  Model
		width  int
		height int
	}{
		{"flow-80", flowModel, 80, 24},
		{"flow-120", flowModel, 120, 30},
		{"ignore-80", ignoreModel, 80, 24},
		{"ignore-120", ignoreModel, 120, 30},
		{"quota-80", quotaGolden(t), 80, 24},
		{"quota-120", quotaGolden(t), 120, 30},
		{"provider-80", providerModel, 80, 24},
		{"provider-120", providerModel, 120, 30},
		{"form-80", formModel, 80, 24},
		{"form-120", formModel, 120, 30},
		{"selected-80", selected, 80, 24},
		{"selected-120", selected, 120, 30},
		{"git-80", gitModel, 80, 28},
		{"git-120", gitModel, 120, 30},
		{"scm-80", scmModel, 80, 24},
		{"scm-120", scmModel, 120, 30},
	} {
		got := normalizeView(tc.model.View(tc.width, tc.height)) + "\n"
		if err := os.WriteFile(filepath.Join("testdata", "up-"+tc.name+".golden"), []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func normalizeView(view string) string {
	lines := strings.Split(ansi.Strip(view), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Join(lines, "\n")
}
