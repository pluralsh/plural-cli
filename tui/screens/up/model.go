// Package up implements the plural-up setup wizard.
package up

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	upbridge "github.com/pluralsh/plural-cli/pkg/bridge/up"
	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/provider"
	"github.com/pluralsh/plural-cli/pkg/utils"
	"github.com/pluralsh/plural-cli/pkg/wkspace"
	"github.com/pluralsh/plural-cli/tui/components/oplog"
	pluralspinner "github.com/pluralsh/plural-cli/tui/components/spinner"
	"github.com/pluralsh/plural-cli/tui/navigation"
	"github.com/pluralsh/plural-cli/tui/theme"
)

type mode uint8

const (
	modeSelectFlow mode = iota
	modeBootstrapRef
	modeSignIn
	modeWorkspace
	modeIgnorePreflights
	modeLoadInstances  // GetConsoleInstances
	modeSelectInstance // choseCluster survey
	modeConsoleLogin   // HandleCdLogin Affirm or token
	modeSelectProvider
	modeProbing
	modeProviderForm
	modeRunPreflights   // provider.Preflights() after survey
	modeIgnoreContinue  // failed check + --ignore-preflights → Enter to continue
	modeBucketPrefix    // self-hosted Configure bucket naming
	modePluralSubdomain // self-hosted ConfigureNetwork onplural.sh
	modeAlreadyInit     // workspace.yaml present — skip provider/git init
	modeEnsuringInit    // ensureWorkspace (domain / branch / gitignore)
	modeSetupGit        // CLI Affirm: setup git repo here? (Y/n)
	modeSelectSCM       // scm.Setup: github / gitlab / bitbucket
	modeSCMSetup        // tea.Exec: device login + create + clone
	modeAppDomain       // askAppDomain parity
	modeSelected        // Plan summary
	modeRunning         // Flush + Generate
	modeDone            // generate finished (or failed)
	modeAffirmDeploy    // self-hosted deployment or Cloud BYOK replacement
	modeQuotaCheck
	modeQuotaReview
	modeDeploying    // up.Context.Deploy (commit prompt mid-Deploy at checkpoint)
	modeDeployCommit // mid-Deploy commit message (TUI textinput; deploy goroutine blocked)
	modeComplete     // deploy finished
)

type keyAction uint8

const (
	keyActionNone keyAction = iota
	keyActionUp
	keyActionDown
	keyActionConfirm
	keyActionBack
	keyActionPgUp
	keyActionPgDown
	keyActionHome
	keyActionEnd
	keyActionExport
)

var keyActionKeystrokes = map[keyAction]string{
	keyActionUp:      "up",
	keyActionDown:    "down",
	keyActionConfirm: "enter",
	keyActionBack:    "esc",
	keyActionPgUp:    "pgup",
	keyActionPgDown:  "pgdown",
	keyActionHome:    "home",
	keyActionEnd:     "end",
	keyActionExport:  "e",
}

func actionForKeystroke(keystroke string) keyAction {
	for action, candidate := range keyActionKeystrokes {
		if keystroke == candidate {
			return action
		}
	}
	return keyActionNone
}

type yesNoOption struct {
	value bool
	title string
	blurb string
}

func ignorePreflightOptions() []yesNoOption {
	return []yesNoOption{
		{value: false, title: "Run checks", blurb: "require permissions and quotas (default)"},
		{value: true, title: "Ignore", blurb: "skip quota checks (--ignore-preflights)"},
	}
}

func setupGitOptions() []yesNoOption {
	return []yesNoOption{
		{value: true, title: "Yes", blurb: "create a git repo here (default)"},
		{value: false, title: "No", blurb: "cancel — clone a repo first"},
	}
}

func setupGitContinueOptions() []yesNoOption {
	return []yesNoOption{
		{value: true, title: "Yes", blurb: "continue to domain and deployment settings"},
		{value: false, title: "No", blurb: "cancel"},
	}
}

func (m Model) affirmDeployOptions() []yesNoOption {
	if m.cloudBYOK() {
		return []yesNoOption{
			{value: true, title: "Yes", blurb: "Replace the existing deployment operator"},
			{value: false, title: "No", blurb: "Keep the existing operator and return"},
		}
	}
	next := "Deploy the management cluster now"
	if m.needsQuotas() {
		next = "Check quotas and review limits before deploying"
	}
	return []yesNoOption{
		{value: true, title: "Yes", blurb: next},
		{value: false, title: "No", blurb: "Return to the generated files and logs"},
	}
}

func consoleCredOptions(priorURL string) []yesNoOption {
	return []yesNoOption{
		{value: true, title: "Yes", blurb: "keep credentials for " + truncate(priorURL, 40)},
		{value: false, title: "No", blurb: "enter a new console access token"},
	}
}

type probeMsg struct {
	result upbridge.ProbeResult
	err    error
}

type optionsMsg struct {
	fieldKey string
	options  []string
	err      error
}

type domainMsg struct {
	options []string
	err     error
	text    bool // free-text domain entry (GCP / default)
	skip    bool // CLI ignored domain setup
}

type preflightMsg struct {
	err error
}

type instancesMsg struct {
	ctx   context.Context
	items []upbridge.ConsoleInstance
	err   error
}

type runDoneMsg struct {
	err    error
	steps  []string
	result upbridge.RunResult
}

type deployDoneMsg struct {
	err       error
	steps     []string
	commitMsg string
}

type scmDoneMsg struct {
	repo string
	err  error
}

type ensureInitMsg struct {
	err error
}

// Model owns Up-wizard interaction state.
type Model struct {
	quota  quotaState
	start  startup
	theme  theme.Theme
	prober upbridge.Prober
	ctx    context.Context

	checks       context.Context
	cancelChecks context.CancelFunc

	mode      mode
	flows     []upbridge.Flow
	providers []upbridge.Provider
	cursor    int
	flow      upbridge.Flow
	provider  upbridge.Provider

	ignorePreflights bool
	gitRef           string
	refReturn        mode

	credSummary         string
	probeWarn           string // shown when continuing after ignored preflight failure
	inGitRepo           bool
	scm                 upbridge.SCMProvider
	scms                []upbridge.SCMProvider
	scmRepo             string
	appDomain           string
	appDomainConfigured bool
	domainPrompted      bool
	domainOpts          []string
	domainNote          string // zone fetch ignored (CLI "ignoring domain setup...")
	spinner             spinner.Model

	bucketPrefix string // self-hosted Configure
	pluralDNS    string // full subdomain.onplural.sh
	alreadyInit  bool   // workspace.yaml present — skip init (CLI ensureWorkspace)

	instances        []upbridge.ConsoleInstance
	cloudInstance    upbridge.ConsoleInstance
	consoleTokenMode bool // true = token textinput; false = use-existing Affirm
	instanceLister   upbridge.InstanceLister
	priorConsole     func() (url, token string)
	saveConsole      func(url, token string) error
	runner           upbridge.Runner
	runSteps         []string
	runErr           error
	importClusterID  string
	operator         *upbridge.OperatorTarget
	replaceOperator  bool
	commitMsg        string
	deployErr        error
	opLog            []string    // terraform / generate lines shown in-TUI
	opLogCh          chan string // active stream (nil when idle)
	opLogY           int         // first visible log line when not following
	opLogFollow      bool        // stick to bottom while streaming / after End
	viewH            int         // last known terminal height (for scroll window)
	viewW            int         // last known terminal width (for wrap-aware scroll)
	commitGate       *commitGate // mid-deploy commit prompt bridge
	exportDir        string      // tests; empty uses cwd
	logExportPath    string
	logExportErr     error

	formInput     textinput.Model
	formFields    []upbridge.FormField
	formIndex     int
	formValues    map[string]string
	optionCursor  int
	freeTextKeys  map[string]bool // Azure "Create new…" → free text
	err           error
	gitChecker    func() bool
	domainLoader  func() domainMsg // tests stub zone listing
	gitAffirmOpen bool             // Esc from domain returns here when Affirm was shown
	// scmSetup stubs SCM auth/create/clone in tests; nil uses upbridge.SetupSCM under tea.Exec.
	scmSetup func(providerID string) (repoName string, err error)
	// registerDomain stubs CreateDomain in tests; nil uses upbridge.RegisterPluralDomain.
	registerDomain func(subdomain string) (fullDomain string, err error)
	// hasWorkspace / loadWorkspace / ensureWorkspace stub the skip-init path in tests.
	hasWorkspace     func() bool
	loadWorkspace    func() (upbridge.ExistingWorkspace, error)
	ensureWorkspace  func(bool) error
	persistAppDomain func(domain string) error
}

// New creates the Up wizard starting at setup-flow selection.
func New(ctx context.Context, t theme.Theme, access appAccess) Model {
	if ctx == nil {
		ctx = context.Background()
	}
	checks, cancelChecks := context.WithCancel(ctx)
	input := textinput.New()
	input.Prompt = "› "
	input.SetWidth(60)
	styles := textinput.DefaultDarkStyles()
	styles.Focused.Text = t.Body
	styles.Focused.Prompt = t.Title
	styles.Focused.Placeholder = t.Muted
	styles.Blurred = styles.Focused
	input.SetStyles(styles)
	return Model{
		theme:          t,
		start:          startup{access: access, check: wkspace.CheckWorkspace, verify: verifyProfile},
		prober:         upbridge.DefaultProber(),
		ctx:            ctx,
		checks:         checks,
		cancelChecks:   cancelChecks,
		mode:           modeSelectFlow,
		flows:          upbridge.Flows(),
		providers:      upbridge.CloudProviders(),
		scms:           upbridge.SCMProviders(),
		formInput:      input,
		spinner:        pluralspinner.New(t),
		gitChecker:     upbridge.InGitRepo,
		instanceLister: upbridge.DefaultInstanceLister(),
		runner:         upbridge.DefaultRunner(),
		opLogFollow:    true,
		priorConsole: func() (string, string) {
			c := upbridge.ReadPriorConsole()
			return c.Url, c.Token
		},
		saveConsole: upbridge.SaveConsoleConfig,
	}
}

func (m Model) Init() tea.Cmd {
	return nil
}

func (m Model) CanGoHome() bool {
	switch m.mode {
	case modeEnsuringInit, modeSCMSetup, modeRunning, modeDeploying, modeDeployCommit:
		return false
	}
	return true
}

// Reset releases the wizard's temporary profile and in-flight checks.
func (m Model) Reset() Model {
	m.cancelChecks()
	m.start.stop()
	m.quota.clear()
	if m.start.restore != nil {
		m.start.restore()
	}
	return New(m.ctx, m.theme, m.start.access)
}

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	if next, cmd, ok := m.applyAsync(msg); ok {
		return next, cmd
	}
	return m.updateInput(msg)
}

func (m Model) applyAsync(msg tea.Msg) (Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case quotaMsg:
		next, cmd := m.applyQuotas(msg)
		return next, cmd, true
	case quotaLinkMsg:
		if m.mode == modeQuotaReview && m.quota.review == msg.review && m.quota.cursor == msg.cursor && msg.err != nil {
			m.quota.showLink = true
		}
		return m, nil, true
	case profileMsg:
		next, cmd := m.applyProfile(msg)
		return next, cmd, true
	case deviceMsg:
		next, cmd := m.applyDevice(msg)
		return next, cmd, true
	case workspaceMsg:
		next, cmd := m.applyWorkspace(msg)
		return next, cmd, true
	case probeMsg:
		next, cmd := m.applyProbe(msg)
		return next, cmd, true
	case preflightMsg:
		next, cmd := m.applyPreflight(msg)
		return next, cmd, true
	case optionsMsg:
		next, cmd := m.applyOptions(msg)
		return next, cmd, true
	case domainMsg:
		next, cmd := m.applyDomain(msg)
		return next, cmd, true
	case instancesMsg:
		next, cmd := m.applyInstances(msg)
		return next, cmd, true
	case runDoneMsg:
		next, cmd := m.applyRunDone(msg)
		return next, cmd, true
	case deployDoneMsg:
		next, cmd := m.applyDeployDone(msg)
		return next, cmd, true
	case scmDoneMsg:
		next, cmd := m.applySCMDone(msg)
		return next, cmd, true
	case ensureInitMsg:
		next, cmd := m.applyEnsureInit(msg)
		return next, cmd, true
	case opLogLineMsg:
		m.opLog = appendOpLog(m.opLog, msg.line)
		if m.opLogCh != nil {
			return m, tea.Batch(m.spinner.Tick, listenOpLog(m.opLogCh)), true
		}
		return m, nil, true
	case tea.WindowSizeMsg:
		m.viewH = msg.Height
		m.viewW = msg.Width
		return m, nil, true
	case commitNeededMsg:
		m.mode = modeDeployCommit
		m.formInput.SetValue("")
		m.formInput.Placeholder = "commit message (empty to skip)"
		m.formInput.Focus()
		m.err = nil
		return m, nil, true
	case spinner.TickMsg:
		return m.applySpinner(msg)
	default:
		return m, nil, false
	}
}

func (m Model) applySpinner(msg spinner.TickMsg) (Model, tea.Cmd, bool) {
	if m.mode != modeQuotaCheck && m.mode != modeProbing && m.mode != modeAppDomain && m.mode != modeRunPreflights && m.mode != modeLoadInstances && m.mode != modeRunning && m.mode != modeDeploying && m.mode != modeSCMSetup && m.mode != modeEnsuringInit {
		return m, nil, true
	}
	if m.mode == modeAppDomain && (len(m.domainOpts) > 0 || m.formInput.Focused()) {
		return m, nil, true
	}
	var cmd tea.Cmd
	m.spinner, cmd = m.spinner.Update(msg)
	return m, cmd, true
}

func (m Model) updateInput(msg tea.Msg) (Model, tea.Cmd) {
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m.updateNonKey(msg)
	}
	if key.Keystroke() == "b" && (m.mode == modeSelectFlow || (m.mode == modeSelected && !m.cloudBYOK())) {
		return m.editBootstrapRef()
	}
	action := actionForKeystroke(key.Keystroke())
	return m.updateByMode(action, key)
}

func (m Model) updateNonKey(msg tea.Msg) (Model, tea.Cmd) {
	switch m.mode {
	case modeProviderForm:
		if !m.currentIsSelect() {
			var cmd tea.Cmd
			m.formInput, cmd = m.formInput.Update(msg)
			return m, cmd
		}
	case modeAppDomain:
		if !m.domainIsSelect() {
			var cmd tea.Cmd
			m.formInput, cmd = m.formInput.Update(msg)
			return m, cmd
		}
	case modeConsoleLogin:
		if m.consoleTokenMode {
			var cmd tea.Cmd
			m.formInput, cmd = m.formInput.Update(msg)
			return m, cmd
		}
	case modeBootstrapRef, modeBucketPrefix, modePluralSubdomain, modeDeployCommit:
		var cmd tea.Cmd
		m.formInput, cmd = m.formInput.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) updateByMode(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch m.mode {
	case modeBootstrapRef:
		return m.updateBootstrapRef(action, key)
	case modeQuotaCheck, modeQuotaReview:
		return m.updateQuotas(action, key)
	case modeSignIn:
		return m.updateSignIn(action, key)
	case modeWorkspace:
		if action == keyActionBack {
			return m.backToChecks()
		}
		if action == keyActionConfirm && m.start.pending == nil {
			return m.beginWorkspace()
		}
		return m, nil
	case modeSelected:
		return m.updateSelected(action)
	case modeRunning, modeDeploying:
		return m.updateOpLogScroll(action)
	case modeSCMSetup, modeEnsuringInit:
		return m, nil // ignore keys while SCM oauth / ensure
	case modeDeployCommit:
		return m.updateDeployCommit(action, key)
	case modeDone:
		return m.updateDone(action)
	case modeComplete:
		return m.updateComplete(action)
	case modeIgnoreContinue:
		return m.updateIgnoreContinue(action)
	case modeAlreadyInit:
		return m.updateAlreadyInit(action)
	case modeBucketPrefix:
		return m.updateBucketPrefix(action, key)
	case modePluralSubdomain:
		return m.updatePluralSubdomain(action, key)
	case modeAffirmDeploy:
		return m.updateAffirmDeploy(action, key)
	case modeAppDomain:
		return m.updateAppDomain(action, key)
	case modeSelectSCM:
		return m.updateSelectSCM(action, key)
	case modeSetupGit:
		return m.updateSetupGit(action, key)
	case modeProviderForm:
		return m.updateProviderForm(action, key)
	case modeRunPreflights, modeProbing, modeLoadInstances:
		return m.updateBusy(action)
	case modeSelectInstance:
		return m.updateSelectInstance(action, key)
	case modeConsoleLogin:
		return m.updateConsoleLogin(action, key)
	case modeSelectProvider:
		return m.updateSelectProvider(action, key)
	case modeIgnorePreflights:
		return m.updateIgnorePreflights(action, key)
	default:
		return m.updateSelectFlow(action, key)
	}
}

func (m Model) updateBusy(action keyAction) (Model, tea.Cmd) {
	if action != keyActionBack {
		return m, nil
	}
	if m.mode == modeLoadInstances {
		return m.updateLoadInstances(action)
	}
	return m.updateProbing(action)
}

func (m Model) updateSelectFlow(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		return m, navigation.Navigate(navigation.Welcome)
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(m.flows)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.selectFlow(m.flows[m.cursor])
	}

	text := keyText(key)
	for i, f := range m.flows {
		if text == flowShortcut(f.ID) || text == string(rune('1'+i)) {
			m.cursor = i
			return m.selectFlow(f)
		}
	}
	return m, nil
}

func (m Model) updateIgnorePreflights(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	opts := ignorePreflightOptions()
	switch action {
	case keyActionBack:
		return m.backToLogin()
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(opts)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.chooseIgnorePreflights(opts[m.cursor].value)
	}

	text := keyText(key)
	switch text {
	case "1", "r":
		m.cursor = 0
		return m.chooseIgnorePreflights(false)
	case "2", "i":
		m.cursor = 1
		return m.chooseIgnorePreflights(true)
	}
	return m, nil
}

func (m Model) updateSelectProvider(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		return m.backToChecks()
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(m.providers)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.beginProviderForm(m.providers[m.cursor])
	}

	text := keyText(key)
	for i, p := range m.providers {
		if text == providerShortcut(p.ID) || text == string(rune('1'+i)) {
			m.cursor = i
			return m.beginProviderForm(p)
		}
	}
	return m, nil
}

func (m Model) updateProbing(action keyAction) (Model, tea.Cmd) {
	if action == keyActionBack {
		m.mode = modeSelectProvider
		m.provider = upbridge.Provider{}
		m.err = nil
		m.cursor = 0
		return m, nil
	}
	return m, nil
}

func (m Model) updateIgnoreContinue(action keyAction) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		if len(m.formFields) > 0 {
			m.mode = modeProviderForm
			m.applyLoadFormField()
			return m, nil
		}
		m.mode = modeSelectProvider
		m.cursor = 0
		return m, nil
	case keyActionConfirm:
		return m.continueAfterIgnoredFailure()
	}
	return m, nil
}

// continueAfterIgnoredFailure advances past the ignore-preflights warning gate.
// Self-hosted still collects Configure (bucket + onplural.sh) before the git Affirm.
func (m Model) continueAfterIgnoredFailure() (Model, tea.Cmd) {
	m.err = nil
	return m.beginAfterPreflight()
}

func (m Model) beginAlreadyInit() (Model, tea.Cmd) {
	load := m.loadWorkspace
	if load == nil {
		load = upbridge.LoadExistingWorkspace
	}
	ws, err := load()
	if err != nil {
		m.err = err
		m.mode = modeWorkspace
		return m, nil
	}
	m.alreadyInit = true
	m.inGitRepo = true
	m.gitAffirmOpen = false
	m.scm = upbridge.SCMProvider{}
	m.scmRepo = ""
	m.bucketPrefix = ws.BucketPrefix
	m.pluralDNS = ws.PluralDNS
	m.appDomain = ws.AppDomain
	m.appDomainConfigured = ws.AppDomainConfigured
	m.provider = providerFromID(m.providers, ws.ProviderID)
	m.formValues = formValuesFromWorkspace(ws)
	m.formFields = m.flow.ProviderFields(upbridge.ProviderFormFields(ws.ProviderID))
	m.credSummary = "workspace.yaml · already initialized"
	m.err = nil
	m.mode = modeAlreadyInit
	return m, nil
}

func providerFromID(providers []upbridge.Provider, id string) upbridge.Provider {
	for _, p := range providers {
		if p.ID == id {
			return p
		}
	}
	return upbridge.Provider{ID: id, Title: id}
}

func formValuesFromWorkspace(ws upbridge.ExistingWorkspace) map[string]string {
	values := map[string]string{"cluster": ws.Cluster}
	switch ws.ProviderID {
	case "aws":
		values["region"] = ws.Region
	case "azure":
		values["location"] = ws.Region
		values["resourceGroup"] = ws.Project
	case "gcp", "google":
		values["region"] = ws.Region
		values["project"] = ws.Project
	default:
		if ws.Region != "" {
			values["region"] = ws.Region
		}
		if ws.Project != "" {
			values["project"] = ws.Project
		}
	}
	return values
}

func (m Model) updateAlreadyInit(action keyAction) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		m.err = nil
		m.alreadyInit = false
		m.provider = upbridge.Provider{}
		m.formFields = nil
		m.formValues = nil
		m.credSummary = ""
		return m.backToChecks()
	case keyActionConfirm:
		m.mode = modeEnsuringInit
		m.err = nil
		return m, tea.Batch(m.spinner.Tick, m.ensureInitCmd())
	}
	return m, nil
}

func (m Model) ensureInitCmd() tea.Cmd {
	ensure := m.ensureWorkspace
	if ensure == nil {
		ensure = upbridge.EnsureExistingWorkspace
	}
	return func() tea.Msg {
		return ensureInitMsg{err: ensure(m.flow.DryRun)}
	}
}

func (m Model) applyEnsureInit(msg ensureInitMsg) (Model, tea.Cmd) {
	if m.mode != modeEnsuringInit {
		return m, nil
	}
	if msg.err != nil {
		m.err = msg.err
		m.mode = modeAlreadyInit
		return m, nil
	}
	m.err = nil
	if m.flow.DryRun {
		return m.beginPlan()
	}
	if m.cloudBYOK() {
		// Require a local selection even when the repo contains a kubeconfig.
		// A kubeconfig from a cloned workspace can contain executable plugins.
		for i, field := range m.formFields {
			if field.Key == "kubeconfig" {
				m.mode, m.formIndex = modeProviderForm, i
				if m.formValues[field.Key] == "" {
					m.formValues[field.Key] = field.Default
				}
				m.applyLoadFormField()
				return m, nil
			}
		}
	}
	return m.beginAppDomain()
}

func (m Model) updateProviderForm(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		m.resetConsoleInput()
		if m.alreadyInit {
			m.mode, m.err = modeAlreadyInit, nil
			return m, nil
		}
		m.mode = modeSelectProvider
		m.provider = upbridge.Provider{}
		m.formFields = nil
		m.formValues = nil
		m.formIndex = 0
		m.credSummary = ""
		m.probeWarn = ""
		m.freeTextKeys = nil
		m.err = nil
		m.cursor = 0
		return m, nil
	case keyActionConfirm:
		if m.currentIsSelect() {
			return m.confirmSelectOption()
		}
		m.saveFormField()
		if !m.validateField() {
			return m, nil
		}
		return m.advanceForm()
	case keyActionDown:
		if m.currentIsSelect() {
			opts := m.currentOptions()
			if m.optionCursor < len(opts)-1 {
				m.optionCursor++
			}
			return m, nil
		}
		m.saveFormField()
		if !m.validateField() {
			return m, nil
		}
		if m.formIndex < len(m.formFields)-1 {
			m.formIndex++
			m.applyLoadFormField()
		}
		return m, nil
	case keyActionUp:
		if m.currentIsSelect() {
			if m.optionCursor > 0 {
				m.optionCursor--
			}
			return m, nil
		}
		m.saveFormField()
		if m.formIndex > 0 && !m.alreadyInit {
			m.formIndex--
			m.applyLoadFormField()
		}
		return m, nil
	}
	if !m.currentIsSelect() {
		var cmd tea.Cmd
		m.formInput, cmd = m.formInput.Update(key)
		return m, cmd
	}
	return m, nil
}

func (m Model) updateSelected(action keyAction) (Model, tea.Cmd) {
	switch action {
	case keyActionConfirm:
		return m.beginRun()
	case keyActionBack:
		m.err = nil
		if m.alreadyInit && !m.domainPrompted {
			m.mode = modeAlreadyInit
			return m, nil
		}
		if !m.flow.DryRun {
			if !m.domainPrompted {
				return m.backFromDomain()
			}
			m.mode = modeAppDomain
			if m.domainIsSelect() {
				m.formInput.Blur()
			} else {
				m.formInput.SetValue(m.appDomain)
				m.formInput.Focus()
			}
			return m, nil
		}
		if len(m.formFields) > 0 {
			m.mode = modeProviderForm
			m.applyLoadFormField()
			return m, nil
		}
		if m.scm.ID != "" {
			m.mode = modeSelectSCM
			m.cursor = 0
			return m, nil
		}
		m.mode = modeSelectProvider
		m.cursor = 0
		return m, nil
	}
	return m, nil
}

func (m Model) updateDone(action keyAction) (Model, tea.Cmd) {
	if m.handleOpLogScroll(action) {
		return m, nil
	}
	switch action {
	case keyActionBack:
		m.mode = modeSelected
		m.runErr = nil
		m.runSteps = nil
		m.opLog = nil
		m.opLogFollow = true
		m.opLogY = 0
		m.logExportPath = ""
		m.logExportErr = nil
		return m, nil
	case keyActionExport:
		m.saveLogs("up-generate")
		return m, nil
	case keyActionConfirm:
		if m.runErr != nil || m.flow.DryRun {
			return m, nil
		}
		// The CLI asks for confirmation only after generation, and only for
		// self-hosted clusters. Keep the generation log available for review.
		if !m.flow.Cloud {
			m.mode, m.cursor = modeAffirmDeploy, 0
			return m, nil
		}
		return m.checkQuotasOrDeploy()
	}
	return m, nil
}

func (m Model) updateComplete(action keyAction) (Model, tea.Cmd) {
	if m.handleOpLogScroll(action) {
		return m, nil
	}
	if action == keyActionExport {
		m.saveLogs("up-deploy")
		return m, nil
	}
	if action == keyActionBack {
		m.mode = modeDone
		m.deployErr, m.err = nil, nil
		return m, nil
	}
	return m, nil
}

func (m Model) updateOpLogScroll(action keyAction) (Model, tea.Cmd) {
	m.handleOpLogScroll(action)
	return m, nil
}

// handleOpLogScroll updates scroll state. Returns true if the action was a scroll key.
func (m *Model) handleOpLogScroll(action keyAction) bool {
	window := m.opLogWindow()
	switch action {
	case keyActionUp:
		m.scrollOpLog(-1, window)
		return true
	case keyActionDown:
		m.scrollOpLog(1, window)
		return true
	case keyActionPgUp:
		m.scrollOpLog(-window, window)
		return true
	case keyActionPgDown:
		m.scrollOpLog(window, window)
		return true
	case keyActionHome:
		m.opLogFollow = false
		m.opLogY = 0
		return true
	case keyActionEnd:
		m.opLogFollow = true
		return true
	}
	return false
}

func (m Model) opLogWindow() int {
	chrome := 4
	if m.mode == modeDone || m.mode == modeComplete {
		chrome = resultHeaderLines
	}
	_, n := logPanelBudget(m.viewH, chrome)
	return n
}

func (m *Model) scrollOpLog(delta, window int) {
	if window <= 0 {
		window = 20
	}
	rows, _ := m.opLogRows(opLogContentWidth(m.viewW))
	maxStart := max(0, len(rows)-window)
	if m.opLogFollow {
		m.opLogY = maxStart
	}
	m.opLogFollow = false
	m.opLogY += delta
	if m.opLogY < 0 {
		m.opLogY = 0
	}
	if m.opLogY >= maxStart {
		m.opLogY = maxStart
		m.opLogFollow = true
	}
}

func (m Model) cloudBYOK() bool {
	return m.flow.Cloud && m.provider.ID == "byok"
}

func (m Model) deployInput() upbridge.DeployInput {
	return upbridge.DeployInput{
		Quotas:           m.quota.review,
		Cloud:            m.flow.Cloud,
		CloudCluster:     m.cloudInstance.Name,
		ImportClusterID:  m.importClusterID,
		Operator:         m.operator,
		ReplaceOperator:  m.replaceOperator,
		IgnorePreflights: m.ignorePreflights,
		CommitMsg:        m.commitMsg,
	}
}

func (m Model) beginDeploy() (Model, tea.Cmd) {
	if m.flow.DryRun {
		return m, nil
	}
	m.mode = modeDeploying
	m.deployErr = nil
	m.runSteps = nil
	m.opLog = nil
	m.opLogFollow = true
	m.opLogY = 0
	m.logExportPath = ""
	m.logExportErr = nil
	m.err = nil
	m.commitMsg = ""
	runner := m.runner
	if runner == nil {
		runner = upbridge.DefaultRunner()
	}
	live := shouldStreamLiveRunner(runner)
	in := m.deployInput()
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if live {
		lines := make(chan string, 256)
		var gate *commitGate
		if !m.cloudBYOK() {
			gate = newCommitGate()
		}
		m.opLogCh = lines
		m.commitGate = gate
		return m, tea.Batch(
			m.spinner.Tick,
			deployStreamCmd(ctx, runner, in, lines, gate),
			listenOpLog(lines),
			listenCommitRequest(gate),
		)
	}
	return m, tea.Batch(m.spinner.Tick, m.deployCmd())
}

func (m Model) deployCmd() tea.Cmd {
	runner := m.runner
	if runner == nil {
		runner = upbridge.DefaultRunner()
	}
	in := m.deployInput()
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		var steps []string
		err := runner.Deploy(ctx, in, func(step string) {
			steps = append(steps, step)
		})
		return deployDoneMsg{err: err, steps: steps, commitMsg: in.CommitMsg}
	}
}

func (m Model) applyDeployDone(msg deployDoneMsg) (Model, tea.Cmd) {
	if m.mode != modeDeploying && m.mode != modeDeployCommit {
		return m, nil
	}
	m.opLogCh = nil
	m.commitGate = nil
	m.formInput.Blur()
	m.replaceOperator = false
	if m.cloudBYOK() && errors.Is(msg.err, console.ErrOperatorExists) {
		m.mode, m.cursor = modeAffirmDeploy, 1 // default to keeping the current operator
		return m, nil
	}
	if len(msg.steps) > 0 {
		m.runSteps = msg.steps
	}
	if msg.commitMsg != "" {
		m.commitMsg = msg.commitMsg
	}
	m.deployErr = msg.err
	m.mode = modeComplete
	m.quota.clear()
	m.opLogFollow = true
	if msg.err != nil {
		m.err = msg.err
		m.saveLogs("up-deploy")
	} else {
		m.err = nil
	}
	return m, nil
}

func (m Model) updateDeployCommit(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionConfirm:
		msg := strings.TrimSpace(m.formInput.Value())
		m.commitMsg = msg
		m.formInput.Blur()
		m.mode = modeDeploying
		gate := m.commitGate
		if gate != nil {
			go func() { gate.reply <- msg }()
		}
		return m, tea.Batch(m.spinner.Tick, listenCommitRequest(gate))
	case keyActionBack:
		// empty commit = skip (same as CLI empty message)
		m.formInput.SetValue("")
		m.formInput.Blur()
		m.mode = modeDeploying
		gate := m.commitGate
		if gate != nil {
			go func() { gate.reply <- "" }()
		}
		return m, tea.Batch(m.spinner.Tick, listenCommitRequest(gate))
	}
	var cmd tea.Cmd
	m.formInput, cmd = m.formInput.Update(key)
	return m, cmd
}

func (m Model) beginRun() (Model, tea.Cmd) {
	if !m.alreadyInit && len(m.formValues) == 0 {
		m.err = fmt.Errorf("provider survey values are required to write workspace.yaml (complete credentials/region first)")
		return m, nil
	}
	m.err = nil
	m.runErr = nil
	m.deployErr = nil
	m.runSteps = nil
	m.opLog = nil
	m.opLogFollow = true
	m.opLogY = 0
	m.importClusterID = ""
	m.operator, m.replaceOperator = nil, false
	m.mode = modeRunning

	runner := m.runner
	if runner == nil {
		runner = upbridge.DefaultRunner()
	}
	in := m.runInput()
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if shouldStreamLiveRunner(runner) {
		lines := make(chan string, 256)
		m.opLogCh = lines
		return m, tea.Batch(m.spinner.Tick, runStreamCmd(ctx, runner, in, lines), listenOpLog(lines))
	}
	return m, tea.Batch(m.spinner.Tick, m.runCmd())
}

func (m Model) runInput() upbridge.RunInput {
	ref := m.bootstrapRef()
	if m.cloudBYOK() {
		ref = ""
	}
	return upbridge.RunInput{
		Flush: upbridge.FlushInput{
			ProviderID:   m.provider.ID,
			Values:       copyStringMap(m.formValues),
			AppDomain:    m.appDomain,
			Cloud:        m.flow.Cloud,
			BucketPrefix: m.bucketPrefix,
			PluralDNS:    m.pluralDNS,
		},
		Generate: upbridge.GenerateInput{
			GitRef:           ref,
			Cloud:            m.flow.Cloud,
			CloudCluster:     m.cloudInstance.Name,
			IgnorePreflights: m.ignorePreflights || m.flow.DryRun,
		},
		SkipFlush: m.alreadyInit,
		DryRun:    m.flow.DryRun,
	}
}

func (m Model) runCmd() tea.Cmd {
	runner := m.runner
	if runner == nil {
		runner = upbridge.DefaultRunner()
	}
	in := m.runInput()
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		var steps []string
		res, err := runner.Run(ctx, in, func(step string) {
			steps = append(steps, step)
		})
		return runDoneMsg{err: err, steps: steps, result: res}
	}
}

func (m Model) applyRunDone(msg runDoneMsg) (Model, tea.Cmd) {
	if m.mode != modeRunning {
		return m, nil
	}
	m.opLogCh = nil
	if len(msg.steps) > 0 {
		m.runSteps = msg.steps
	}
	m.importClusterID = msg.result.ImportClusterID
	m.operator = msg.result.Operator
	m.runErr = msg.err
	m.mode = modeDone
	m.opLogFollow = true // jump to end so latest output is visible
	if msg.err != nil {
		m.err = msg.err
		m.saveLogs("up-generate")
	} else {
		m.err = nil
	}
	return m, nil
}

func (m *Model) saveLogs(kind string) {
	runErr := m.runErr
	if kind == "up-deploy" {
		runErr = m.deployErr
	}
	path, err := oplog.Write(m.exportDir, kind, m.opLog, runErr)
	m.logExportPath = path
	m.logExportErr = err
}

func (m Model) updateSetupGit(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	opts := m.gitAffirmOptions()
	switch action {
	case keyActionBack:
		m.err = nil
		if !m.flow.Cloud {
			return m.beginPluralSubdomain()
		}
		if m.probeWarn != "" {
			m.mode = modeIgnoreContinue
			return m, nil
		}
		if len(m.formFields) > 0 {
			m.mode = modeProviderForm
			m.applyLoadFormField()
			return m, nil
		}
		m.mode = modeSelectProvider
		m.cursor = 0
		return m, nil
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(opts)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.chooseSetupGit(opts[m.cursor].value)
	}
	text := keyText(key)
	switch text {
	case "1", "y", "Y":
		m.cursor = 0
		return m.chooseSetupGit(true)
	case "2", "n", "N":
		m.cursor = 1
		return m.chooseSetupGit(false)
	}
	return m, nil
}

func (m Model) gitAffirmOptions() []yesNoOption {
	if m.inGitRepo {
		return setupGitContinueOptions()
	}
	return setupGitOptions()
}

func (m Model) updateSelectSCM(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		m.mode = modeSetupGit
		m.cursor = 0
		m.scm = upbridge.SCMProvider{}
		return m, nil
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(m.scms)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.chooseSCM(m.scms[m.cursor])
	}
	text := keyText(key)
	for i, s := range m.scms {
		if text == string(rune('1'+i)) || text == scmShortcut(s.ID) {
			m.cursor = i
			return m.chooseSCM(s)
		}
	}
	return m, nil
}

func (m Model) backFromDomain() (Model, tea.Cmd) {
	if m.scm.ID != "" {
		m.mode = modeSelectSCM
		m.cursor = 0
		for i, s := range m.scms {
			if s.ID == m.scm.ID {
				m.cursor = i
				break
			}
		}
		return m, nil
	}
	// Affirm was shown this run — Esc returns there (ignore-continue or !inGit).
	if m.gitAffirmOpen {
		m.mode = modeSetupGit
		m.cursor = 0
		return m, nil
	}
	if m.alreadyInit {
		m.mode = modeAlreadyInit
		return m, nil
	}
	if !m.flow.Cloud {
		return m.beginPluralSubdomain()
	}
	if len(m.formFields) > 0 {
		m.mode = modeProviderForm
		m.applyLoadFormField()
		return m, nil
	}
	m.mode = modeSelectProvider
	return m, nil
}

func (m Model) updateAppDomain(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		return m.backFromDomain()
	case keyActionConfirm:
		return m.confirmAppDomain()
	case keyActionDown:
		if m.domainIsSelect() && m.optionCursor < len(m.domainOpts)-1 {
			m.optionCursor++
		}
		return m, nil
	case keyActionUp:
		if m.domainIsSelect() && m.optionCursor > 0 {
			m.optionCursor--
		}
		return m, nil
	}
	if !m.domainIsSelect() {
		var cmd tea.Cmd
		m.formInput, cmd = m.formInput.Update(key)
		return m, cmd
	}
	return m, nil
}

func (m Model) updateAffirmDeploy(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	opts := m.affirmDeployOptions()
	switch action {
	case keyActionBack:
		return m.chooseAffirmDeploy(false)
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(opts)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.chooseAffirmDeploy(opts[m.cursor].value)
	}
	text := keyText(key)
	switch text {
	case "1", "y", "Y":
		m.cursor = 0
		return m.chooseAffirmDeploy(true)
	case "2", "n", "N":
		m.cursor = 1
		return m.chooseAffirmDeploy(false)
	}
	return m, nil
}

func (m Model) selectFlow(f upbridge.Flow) (Model, tea.Cmd) {
	m.flow = f
	m.err, m.ignorePreflights, m.cursor = nil, false, 0
	m.instances, m.cloudInstance = nil, upbridge.ConsoleInstance{}
	m.alreadyInit, m.appDomainConfigured, m.domainPrompted = false, false, false
	m.provider, m.scm = upbridge.Provider{}, upbridge.SCMProvider{}
	m.bucketPrefix, m.pluralDNS, m.appDomain, m.scmRepo, m.probeWarn = "", "", "", "", ""
	m.formValues, m.formFields = nil, nil
	m.resetConsoleInput()
	return m.loadProfile()
}

func (m Model) chooseIgnorePreflights(ignore bool) (Model, tea.Cmd) {
	m.ignorePreflights = ignore
	return m.beginWorkspace()
}

// openWorkspace resumes an existing workspace or starts provider setup.
func (m Model) openWorkspace() (Model, tea.Cmd) {
	check := m.hasWorkspace
	if check == nil {
		check = upbridge.HasWorkspace
	}
	if check() {
		return m.beginAlreadyInit()
	}
	m.mode = modeSelectProvider
	m.cursor = 0
	return m, nil
}

func (m Model) readPriorConsole() (url, token string) {
	if m.priorConsole != nil {
		return m.priorConsole()
	}
	c := upbridge.ReadPriorConsole()
	return c.Url, c.Token
}

func (m Model) resetConsoleInput() {
	m.formInput.EchoMode = textinput.EchoNormal
	m.formInput.SetValue("")
	m.formInput.Placeholder = ""
	m.formInput.Blur()
	m.consoleTokenMode = false
}

func (m Model) beginLoadInstances() (Model, tea.Cmd) {
	m.mode = modeLoadInstances
	m.start.begin(m.ctx, "Loading Console instances…")
	m.instances = nil
	m.cloudInstance = upbridge.ConsoleInstance{}
	m.err = nil
	m.resetConsoleInput()
	return m, tea.Batch(m.spinner.Tick, m.listInstancesCmd())
}

func (m Model) listInstancesCmd() tea.Cmd {
	lister := m.instanceLister
	if lister == nil {
		lister = upbridge.DefaultInstanceLister()
	}
	ctx := m.start.pending
	return func() tea.Msg {
		items, err := lister.List(ctx)
		return instancesMsg{ctx: ctx, items: items, err: err}
	}
}

func (m Model) applyInstances(msg instancesMsg) (Model, tea.Cmd) {
	if m.mode != modeLoadInstances || msg.ctx != m.start.pending {
		return m, nil
	}
	m.start.stop()
	if msg.err != nil {
		return m.backToSignIn(fmt.Errorf("could not load Console instances. Check your connection or sign in again"))
	}
	if len(msg.items) == 0 {
		return m.backToSignIn(fmt.Errorf("no Console instances are available for this account. Choose another account or setup mode"))
	}
	m.instances = msg.items
	m.err = nil
	if len(msg.items) == 1 {
		return m.chooseInstance(msg.items[0])
	}
	priorURL, _ := m.readPriorConsole()
	m.mode = modeSelectInstance
	m.cursor = upbridge.DefaultInstanceIndex(msg.items, priorURL)
	return m, nil
}

func (m Model) updateLoadInstances(action keyAction) (Model, tea.Cmd) {
	if action == keyActionBack {
		return m.backToSignIn(nil)
	}
	return m, nil
}

func (m Model) updateSelectInstance(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		return m.backToSignIn(nil)
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(m.instances)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		if m.cursor >= 0 && m.cursor < len(m.instances) {
			return m.chooseInstance(m.instances[m.cursor])
		}
		return m, nil
	}
	text := keyText(key)
	for i := range m.instances {
		if text == string(rune('1'+i)) {
			m.cursor = i
			return m.chooseInstance(m.instances[i])
		}
	}
	return m, nil
}

func (m Model) chooseInstance(inst upbridge.ConsoleInstance) (Model, tea.Cmd) {
	m.cloudInstance = inst
	m.err = nil
	return m.beginConsoleLogin()
}

func (m Model) beginConsoleLogin() (Model, tea.Cmd) {
	m.mode = modeConsoleLogin
	m.err = nil
	priorURL, priorToken := m.readPriorConsole()
	if priorToken != "" && upbridge.PriorConsoleMatches(priorURL, m.cloudInstance.URL) {
		m.resetConsoleInput()
		m.consoleTokenMode = false
		m.cursor = 0 // Yes keep existing
		return m, nil
	}
	return m.beginConsoleToken()
}

func (m Model) beginConsoleToken() (Model, tea.Cmd) {
	m.consoleTokenMode = true
	m.mode = modeConsoleLogin
	m.err = nil
	m.formInput.EchoMode = textinput.EchoPassword
	m.formInput.EchoCharacter = '*'
	m.formInput.SetValue("")
	m.formInput.Placeholder = "console access token"
	m.formInput.Focus()
	return m, nil
}

func (m Model) updateConsoleLogin(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	if m.consoleTokenMode {
		return m.updateConsoleToken(action, key)
	}
	priorURL, _ := m.readPriorConsole()
	opts := consoleCredOptions(priorURL)
	switch action {
	case keyActionBack:
		m.resetConsoleInput()
		if len(m.instances) > 1 {
			m.mode = modeSelectInstance
			m.cursor = upbridge.DefaultInstanceIndex(m.instances, priorURL)
			return m, nil
		}
		return m.backToSignIn(nil)
	case keyActionUp:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case keyActionDown:
		if m.cursor < len(opts)-1 {
			m.cursor++
		}
		return m, nil
	case keyActionConfirm:
		return m.chooseConsoleCreds(opts[m.cursor].value)
	}
	text := keyText(key)
	switch text {
	case "1", "y", "Y":
		m.cursor = 0
		return m.chooseConsoleCreds(true)
	case "2", "n", "N":
		m.cursor = 1
		return m.chooseConsoleCreds(false)
	}
	return m, nil
}

func (m Model) chooseConsoleCreds(keep bool) (Model, tea.Cmd) {
	if keep {
		return m.finishConsoleLogin("")
	}
	return m.beginConsoleToken()
}

func (m Model) updateConsoleToken(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		priorURL, priorToken := m.readPriorConsole()
		if priorToken != "" && upbridge.PriorConsoleMatches(priorURL, m.cloudInstance.URL) {
			m.resetConsoleInput()
			m.consoleTokenMode = false
			m.cursor = 0
			m.err = nil
			return m, nil
		}
		m.resetConsoleInput()
		if len(m.instances) > 1 {
			m.mode = modeSelectInstance
			m.cursor = upbridge.DefaultInstanceIndex(m.instances, priorURL)
			return m, nil
		}
		return m.backToSignIn(nil)
	case keyActionConfirm:
		token := strings.TrimSpace(m.formInput.Value())
		if token == "" {
			m.err = fmt.Errorf("console access token is required")
			return m, nil
		}
		return m.finishConsoleLogin(token)
	}
	var cmd tea.Cmd
	m.formInput, cmd = m.formInput.Update(key)
	return m, cmd
}

func (m Model) finishConsoleLogin(newToken string) (Model, tea.Cmd) {
	priorURL, priorToken := m.readPriorConsole()
	url := m.cloudInstance.URL
	token := priorToken
	confURL := priorURL

	if newToken != "" {
		token = newToken
		confURL = url
	} else if !upbridge.PriorConsoleMatches(priorURL, url) {
		m.err = fmt.Errorf("console credentials do not match the selected instance")
		return m, nil
	}
	if confURL == "" {
		confURL = url
	}

	if strings.TrimSpace(token) == "" {
		return m.beginConsoleToken()
	}
	if err := upbridge.ValidateConsoleConfig(m.instances, console.Config{Url: confURL, Token: token}); err != nil {
		m.err = err
		return m, nil
	}

	if newToken != "" {
		save := m.saveConsole
		if save == nil {
			save = upbridge.SaveConsoleConfig
		}
		if err := save(url, token); err != nil {
			m.err = err
			return m, nil
		}
	}
	m.resetConsoleInput()
	m.err = nil
	return m.afterLogin()
}

func (m Model) beginProviderForm(p upbridge.Provider) (Model, tea.Cmd) {
	m.provider = p
	m.mode = modeProbing
	m.formFields = nil
	m.formValues = nil
	m.formIndex = 0
	m.credSummary = ""
	m.probeWarn = ""
	m.freeTextKeys = nil
	m.err = nil
	return m, tea.Batch(m.spinner.Tick, m.probeCmd())
}

// A provider may finish after the user has left and reopened the wizard.
// Cancel its work on reset and discard results even if it ignored cancellation.
func (m Model) providerCheck(check func(context.Context) tea.Msg) tea.Cmd {
	ctx := m.checks
	return func() tea.Msg {
		if ctx.Err() != nil {
			return nil
		}
		msg := check(ctx)
		if ctx.Err() != nil {
			return nil
		}
		return msg
	}
}

func (m Model) probeCmd() tea.Cmd {
	prober := m.prober
	providerID := m.provider.ID
	return m.providerCheck(func(ctx context.Context) tea.Msg {
		res, err := prober.Probe(ctx, providerID)
		return probeMsg{result: res, err: err}
	})
}

func (m Model) applyProbe(msg probeMsg) (Model, tea.Cmd) {
	if m.mode != modeProbing {
		return m, nil
	}
	if msg.err != nil {
		// An ignored permission check can use a completed form. A failed
		// credential probe cannot supply the required survey values.
		m.probeWarn = ""
		m.err = msg.err
		m.mode = modeSelectProvider
		m.cursor = 0
		for i, p := range m.providers {
			if p.ID == m.provider.ID {
				m.cursor = i
				break
			}
		}
		return m, nil
	}
	m.probeWarn = ""
	m.credSummary = msg.result.Summary
	return m.openForm(msg.result.Fields), nil
}

func (m Model) submitProviderForm() (Model, tea.Cmd) {
	m.formInput.Blur()
	for i, field := range m.formFields {
		if err := field.Validate(m.formValues[field.Key]); err != nil {
			m.err = err
			m.formIndex = i
			m.applyLoadFormField()
			return m, nil
		}
		if field.Key == "kubeconfig" {
			path, err := upbridge.KubeconfigPath(m.formValues[field.Key])
			if err != nil {
				m.err = err
				m.formIndex = i
				m.applyLoadFormField()
				return m, nil
			}
			m.formValues[field.Key] = path
		}
	}
	m.err = nil
	if m.alreadyInit && m.cloudBYOK() {
		return m.beginAppDomain()
	}
	if m.flow.DryRun {
		return m.beginAfterPreflight()
	}
	m.mode = modeRunPreflights
	return m, tea.Batch(m.spinner.Tick, m.preflightCmd())
}

func (m Model) preflightCmd() tea.Cmd {
	prober := m.prober
	providerID := m.provider.ID
	values := copyStringMap(m.formValues)
	return m.providerCheck(func(ctx context.Context) tea.Msg {
		return preflightMsg{err: prober.Preflights(ctx, providerID, values)}
	})
}

func (m Model) applyPreflight(msg preflightMsg) (Model, tea.Cmd) {
	if m.mode != modeRunPreflights {
		return m, nil
	}
	if msg.err != nil {
		m.probeWarn = msg.err.Error()
		if m.ignorePreflights {
			// CLI: print warning and continue to git Affirm / Flush.
			m.err = nil
			m.mode = modeIgnoreContinue
			return m, nil
		}
		m.err = fmt.Errorf("preflight checks failed: %w (rerun with --ignore-preflights to skip)", msg.err)
		m.mode = modeProviderForm
		m.applyLoadFormField()
		return m, nil
	}
	m.probeWarn = ""
	return m.beginAfterPreflight()
}

// beginAfterPreflight continues after successful (or ignored) preflights.
// Self-hosted mirrors ProjectManifest.Configure before the git Affirm.
func (m Model) beginAfterPreflight() (Model, tea.Cmd) {
	if !m.flow.Cloud {
		return m.beginBucketPrefix()
	}
	return m.beginGitStep()
}

func (m Model) beginBucketPrefix() (Model, tea.Cmd) {
	m.mode = modeBucketPrefix
	m.err = nil
	m.formInput.SetValue(m.bucketPrefix)
	m.formInput.Placeholder = "e.g. acme"
	m.formInput.Focus()
	return m, nil
}

func (m Model) beginPluralSubdomain() (Model, tea.Cmd) {
	m.mode = modePluralSubdomain
	m.err = nil
	hint := strings.TrimSuffix(m.pluralDNS, ".onplural.sh")
	m.formInput.SetValue(hint)
	m.formInput.Placeholder = "e.g. acme"
	m.formInput.Focus()
	return m, nil
}

func (m Model) updateBucketPrefix(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		m.formInput.Blur()
		m.err = nil
		if m.probeWarn != "" {
			m.mode = modeIgnoreContinue
			return m, nil
		}
		if len(m.formFields) > 0 {
			m.mode = modeProviderForm
			m.applyLoadFormField()
			return m, nil
		}
		m.mode = modeSelectProvider
		return m, nil
	case keyActionConfirm:
		return m.confirmBucketPrefix()
	}
	var cmd tea.Cmd
	m.formInput, cmd = m.formInput.Update(key)
	return m, cmd
}

func (m Model) confirmBucketPrefix() (Model, tea.Cmd) {
	val := strings.TrimSpace(m.formInput.Value())
	if err := upbridge.ValidateBucketPrefix(val); err != nil {
		m.err = err
		return m, nil
	}
	m.bucketPrefix = val
	m.err = nil
	m.formInput.Blur()
	return m.beginPluralSubdomain()
}

func (m Model) updatePluralSubdomain(action keyAction, key tea.KeyPressMsg) (Model, tea.Cmd) {
	switch action {
	case keyActionBack:
		m.formInput.Blur()
		m.err = nil
		return m.beginBucketPrefix()
	case keyActionConfirm:
		return m.confirmPluralSubdomain()
	}
	var cmd tea.Cmd
	m.formInput, cmd = m.formInput.Update(key)
	return m, cmd
}

func (m Model) confirmPluralSubdomain() (Model, tea.Cmd) {
	sub := strings.TrimSpace(m.formInput.Value())
	if err := upbridge.ValidatePluralSubdomain(sub); err != nil {
		m.err = err
		return m, nil
	}
	full := upbridge.PluralDomain(sub)
	if !m.flow.DryRun {
		register := m.registerDomain
		if register == nil {
			register = upbridge.RegisterPluralDomain
		}
		var err error
		full, err = register(sub)
		if err != nil {
			m.err = err
			return m, nil
		}
	}
	m.pluralDNS = full
	m.err = nil
	m.formInput.Blur()
	return m.beginGitStep()
}

func (m Model) beginGitStep() (Model, tea.Cmd) {
	check := m.gitChecker
	if check == nil {
		check = upbridge.InGitRepo
	}
	m.inGitRepo = check()
	m.err = nil
	if m.inGitRepo {
		m.gitAffirmOpen = false
		return m.afterGitReady()
	}
	// Default Yes — same as survey.Confirm Default: true
	m.mode = modeSetupGit
	m.gitAffirmOpen = true
	m.cursor = 0
	return m, nil
}

func (m Model) chooseSetupGit(yes bool) (Model, tea.Cmd) {
	if !yes {
		if m.inGitRepo {
			m.err = fmt.Errorf("cancelled continuing plural up init")
			return m, nil
		}
		m.err = fmt.Errorf("you're not in a git repository, either clone one directly or let us set it up for you")
		return m, nil
	}
	m.err = nil
	if m.inGitRepo {
		// CLI skips Affirm + scm.Setup when already in a work tree.
		return m.afterGitReady()
	}
	// CLI runs scm.Setup() — first prompt is SCM provider select.
	m.mode = modeSelectSCM
	m.cursor = 0
	m.scm = upbridge.SCMProvider{}
	return m, nil
}

func (m Model) chooseSCM(s upbridge.SCMProvider) (Model, tea.Cmd) {
	m.scm = s
	m.err = nil
	m.scmRepo = ""
	m.mode = modeSCMSetup
	setup := m.scmSetup
	useExec := setup == nil
	if setup == nil {
		setup = upbridge.SetupSCM
	}
	cmd := scmSetupCmd(s.ID, setup, useExec)
	if useExec {
		// Terminal is released for oauth/survey — no TUI spinner ticks during Exec.
		return m, cmd
	}
	return m, tea.Batch(m.spinner.Tick, cmd)
}

func (m Model) applySCMDone(msg scmDoneMsg) (Model, tea.Cmd) {
	if m.mode != modeSCMSetup {
		return m, nil
	}
	if msg.err != nil {
		m.err = msg.err
		m.mode = modeSelectSCM
		return m, nil
	}
	m.scmRepo = msg.repo
	m.err = nil
	m.inGitRepo = true
	return m.afterGitReady()
}

func (m Model) afterGitReady() (Model, tea.Cmd) {
	if m.flow.DryRun {
		return m.beginPlan()
	}
	return m.beginAppDomain()
}

func (m Model) beginAppDomain() (Model, tea.Cmd) {
	if skip, ok := utils.GetEnvBoolValue("PLURAL_UP_SKIP_APP_DOMAIN"); ok && skip {
		return m.beginPlan()
	}
	if m.appDomainConfigured || strings.TrimSpace(m.appDomain) != "" {
		return m.beginPlan()
	}
	m.mode = modeAppDomain
	m.appDomain = ""
	m.domainOpts = nil
	m.optionCursor = 0
	m.err = nil
	m.formInput.SetValue("")
	m.formInput.Placeholder = "leave empty to skip"
	m.formInput.Focus()
	return m, tea.Batch(m.spinner.Tick, m.loadDomainCmd())
}

func (m Model) loadDomainCmd() tea.Cmd {
	if m.domainLoader != nil {
		loader := m.domainLoader
		return func() tea.Msg { return loader() }
	}
	providerID := m.provider.ID
	region := strings.TrimSpace(m.formValues["region"])
	if region == "" {
		region = strings.TrimSpace(m.formValues["location"])
	}
	resourceGroup := strings.TrimSpace(m.formValues["resourceGroup"])
	return m.providerCheck(func(ctx context.Context) tea.Msg {
		switch providerID {
		case "aws":
			if region == "" {
				return domainMsg{text: true}
			}
			zones, err := provider.AWSHostedZones(ctx, region)
			if err != nil {
				// CLI: print error, "ignoring domain setup...", continue
				return domainMsg{err: err, skip: true}
			}
			return domainMsg{options: append([]string{upbridge.DomainNoneOption}, zones...)}
		case "azure":
			if resourceGroup == "" {
				return domainMsg{text: true}
			}
			zones, err := provider.AzureDNSZones(ctx, resourceGroup)
			if err != nil {
				return domainMsg{err: err, skip: true}
			}
			if len(zones) == 0 {
				return domainMsg{skip: true}
			}
			return domainMsg{options: append([]string{upbridge.DomainNoneOption}, zones...)}
		default:
			return domainMsg{text: true}
		}
	})
}

func (m Model) applyDomain(msg domainMsg) (Model, tea.Cmd) {
	if m.mode != modeAppDomain {
		return m, nil
	}
	if msg.skip {
		if msg.err != nil {
			m.domainNote = msg.err.Error()
		}
		m.appDomain = ""
		return m.beginPlan()
	}
	m.domainPrompted = true
	if msg.text || len(msg.options) == 0 {
		m.domainOpts = nil
		m.formInput.Focus()
		return m, nil
	}
	m.domainOpts = msg.options
	m.optionCursor = 0
	m.formInput.Blur()
	return m, nil
}

func (m Model) domainIsSelect() bool {
	return len(m.domainOpts) > 0
}

func (m Model) confirmAppDomain() (Model, tea.Cmd) {
	if m.domainIsSelect() {
		chosen := m.domainOpts[m.optionCursor]
		if chosen == upbridge.DomainNoneOption {
			m.appDomain = ""
		} else {
			m.appDomain = chosen
		}
	} else {
		m.appDomain = strings.TrimSpace(m.formInput.Value())
	}
	m.appDomainConfigured = true
	m.formInput.Blur()
	m.err = nil
	if err := m.persistAppDomainChoice(m.appDomain); err != nil {
		m.err = err
		return m, nil
	}
	return m.beginPlan()
}

func (m Model) persistAppDomainChoice(domain string) error {
	if m.persistAppDomain != nil {
		return m.persistAppDomain(domain)
	}
	if m.alreadyInit {
		return upbridge.PersistAppDomain(domain)
	}
	return nil
}

func (m Model) beginPlan() (Model, tea.Cmd) {
	m.mode = modeSelected
	m.err = nil
	return m, nil
}

func (m Model) chooseAffirmDeploy(yes bool) (Model, tea.Cmd) {
	if !yes {
		m.mode = modeDone
		return m, nil
	}
	m.replaceOperator = m.cloudBYOK()
	return m.checkQuotasOrDeploy()
}

func (m Model) checkQuotasOrDeploy() (Model, tea.Cmd) {
	if m.needsQuotas() {
		return m.beginQuotas(0)
	}
	return m.beginDeploy()
}

func scmShortcut(id string) string {
	switch id {
	case "github":
		return "g"
	case "gitlab":
		return "l"
	case "bitbucket":
		return "b"
	default:
		return ""
	}
}

func (m Model) openForm(fields []upbridge.FormField) Model {
	m.mode = modeProviderForm
	m.formFields = m.flow.ProviderFields(fields)
	m.formIndex = 0
	m.formValues = map[string]string{}
	m.freeTextKeys = map[string]bool{}
	for _, field := range m.formFields {
		if field.Default != "" {
			m.formValues[field.Key] = field.Default
		}
	}
	m.err = nil
	m.syncOptionCursor()
	m.applyLoadFormField()
	return m
}

func (m Model) applyOptions(msg optionsMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.err = msg.err
		return m, nil
	}
	for i := range m.formFields {
		if m.formFields[i].Key == msg.fieldKey {
			m.formFields[i].Options = msg.options
			if cur := m.formValues[msg.fieldKey]; cur != "" {
				found := false
				for _, opt := range msg.options {
					if opt == cur {
						found = true
						break
					}
				}
				if !found && len(msg.options) > 0 {
					m.formValues[msg.fieldKey] = ""
				}
			}
			if m.formValues[msg.fieldKey] == "" && m.formFields[i].Default != "" {
				for _, opt := range msg.options {
					if opt == m.formFields[i].Default {
						m.formValues[msg.fieldKey] = opt
						break
					}
				}
			}
			break
		}
	}
	if m.currentFieldKey() == msg.fieldKey {
		m.syncOptionCursor()
	}
	m.err = nil
	return m, nil
}

func (m Model) confirmSelectOption() (Model, tea.Cmd) {
	opts := m.currentOptions()
	if len(opts) == 0 {
		return m, nil
	}
	if m.optionCursor < 0 || m.optionCursor >= len(opts) {
		m.optionCursor = 0
	}
	chosen := opts[m.optionCursor]
	key := m.currentFieldKey()
	if chosen == provider.CreateNewOption {
		m.freeTextKeys[key] = true
		m.formValues[key] = ""
		m.applyLoadFormField()
		return m, nil
	}
	m.formValues[key] = chosen
	return m.advanceForm()
}

func (m Model) advanceForm() (Model, tea.Cmd) {
	var refresh tea.Cmd
	if m.provider.ID == "gcp" && m.currentFieldKey() == "project" {
		refresh = m.refreshFieldOptions("region")
	}
	if m.formIndex < len(m.formFields)-1 {
		m.formIndex++
		m.err = nil
		m.applyLoadFormField()
		return m, refresh
	}
	return m.submitProviderForm()
}

func (m Model) refreshFieldOptions(fieldKey string) tea.Cmd {
	prober := m.prober
	providerID := m.provider.ID
	values := copyStringMap(m.formValues)
	return m.providerCheck(func(ctx context.Context) tea.Msg {
		opts, err := prober.FieldOptions(ctx, providerID, fieldKey, values)
		return optionsMsg{fieldKey: fieldKey, options: opts, err: err}
	})
}

func (m *Model) validateField() bool {
	field := m.formFields[m.formIndex]
	m.err = field.Validate(m.formValues[field.Key])
	return m.err == nil
}

func (m *Model) saveFormField() {
	if m.formValues == nil {
		m.formValues = map[string]string{}
	}
	if m.formIndex >= 0 && m.formIndex < len(m.formFields) && !m.currentIsSelect() {
		m.formValues[m.formFields[m.formIndex].Key] = strings.TrimSpace(m.formInput.Value())
	}
}

func (m *Model) applyLoadFormField() {
	if m.formIndex < 0 || m.formIndex >= len(m.formFields) {
		return
	}
	m.syncOptionCursor()
	if m.currentIsSelect() {
		m.formInput.Blur()
		return
	}
	field := m.formFields[m.formIndex]
	m.formInput.EchoMode = textinput.EchoNormal
	if field.Key == "database" {
		m.formInput.EchoMode = textinput.EchoPassword
		m.formInput.EchoCharacter = '*'
	}
	m.formInput.SetValue(m.formValues[field.Key])
	m.formInput.Placeholder = field.Placeholder
	if m.formInput.Placeholder == "" {
		m.formInput.Placeholder = field.Label
	}
	m.formInput.Focus()
}

func (m *Model) syncOptionCursor() {
	opts := m.currentOptions()
	cur := m.formValues[m.currentFieldKey()]
	m.optionCursor = 0
	for i, opt := range opts {
		if opt == cur {
			m.optionCursor = i
			return
		}
	}
	field := m.currentField()
	if field.Default != "" {
		for i, opt := range opts {
			if opt == field.Default {
				m.optionCursor = i
				return
			}
		}
	}
}

func (m Model) currentField() upbridge.FormField {
	if m.formIndex < 0 || m.formIndex >= len(m.formFields) {
		return upbridge.FormField{}
	}
	return m.formFields[m.formIndex]
}

func (m Model) currentFieldKey() string {
	return m.currentField().Key
}

func (m Model) currentOptions() []string {
	return m.currentField().Options
}

func (m Model) currentIsSelect() bool {
	key := m.currentFieldKey()
	if m.freeTextKeys[key] {
		return false
	}
	return len(m.currentOptions()) > 0
}

func keyText(key tea.KeyPressMsg) string {
	text := key.Text
	if text == "" && key.Code > 0 && key.Code < 128 {
		text = string(rune(key.Code))
	}
	return text
}

func flowShortcut(id string) string {
	switch id {
	case "self-hosted":
		return "s"
	case "cloud":
		return "c"
	case "dry-run":
		return "d"
	case "cloud-dry-run":
		return "x"
	default:
		return ""
	}
}

func providerShortcut(id string) string {
	switch id {
	case "aws":
		return "a"
	case "azure":
		return "z"
	case "gcp":
		return "g"
	case "byok":
		return "b"
	default:
		return ""
	}
}

func formValue(values map[string]string, key string) string {
	if v := strings.TrimSpace(values[key]); v != "" {
		if key == "database" {
			return "********"
		}
		return v
	}
	return "—"
}

func truncate(v string, n int) string {
	if len(v) <= n {
		return v
	}
	return v[:n-1] + "…"
}

func yesNoLabel(v bool) string {
	if v {
		return "ignored (--ignore-preflights)"
	}
	return "run (default)"
}

func copyStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// SelectedFlow returns the chosen flow id, or empty if none yet.
func (m Model) SelectedFlow() string { return m.flow.ID }

// SelectedProvider returns the chosen provider id, or empty if none yet.
func (m Model) SelectedProvider() string { return m.provider.ID }

// Cloud reports whether the chosen flow uses --cloud.
func (m Model) Cloud() bool { return m.flow.Cloud }

// DryRun reports whether the chosen flow uses --dry-run.
func (m Model) DryRun() bool { return m.flow.DryRun }

// IgnorePreflights reports whether --ignore-preflights was chosen.
func (m Model) IgnorePreflights() bool { return m.ignorePreflights }
