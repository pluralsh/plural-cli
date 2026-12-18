package up

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"

	upbridge "github.com/pluralsh/plural-cli/pkg/bridge/up"
	"github.com/pluralsh/plural-cli/tui/components/page"
)

func (m Model) View(width, height int) string {
	width, height = page.Size(width, height)
	if width < page.MinimumWidth || height < page.MinimumHeight {
		return page.Unsupported(m.theme, width, height)
	}
	contentWidth := page.ContentWidth(width)
	body, help := m.bodyAndHelp(contentWidth, height)
	return page.RenderWithHome(m.theme, width, height, "Up", m.headerStatus(), body, help, m.CanGoHome())
}

func (m Model) headerStatus() string {
	switch m.mode {
	case modeQuotaCheck:
		return m.theme.Muted.Render("Checking quotas…")
	case modeQuotaReview:
		return m.quotaStatus()
	case modeSignIn:
		return m.theme.Muted.Render("Plural account")
	case modeWorkspace:
		return m.theme.Muted.Render("Workspace")
	case modeIgnorePreflights:
		return m.theme.Muted.Render("Preflight checks")
	case modeLoadInstances:
		return m.theme.Muted.Render("loading Console instances…")
	case modeSelectInstance:
		return m.theme.Muted.Render("step · Console instance")
	case modeConsoleLogin:
		return m.headerConsoleLogin()
	case modeSelectProvider:
		return m.theme.Muted.Render("Cloud provider")
	case modeProbing:
		return m.theme.Muted.Render("checking credentials…")
	case modeProviderForm:
		return m.theme.Muted.Render("Provider setup · " + m.provider.Title)
	case modeRunPreflights:
		return m.theme.Muted.Render("running preflights…")
	case modeIgnoreContinue:
		return m.theme.Muted.Render("continuing · ignored failures")
	case modeAlreadyInit:
		return m.theme.Muted.Render("step · already initialized")
	case modeEnsuringInit:
		return m.theme.Muted.Render("checking workspace…")
	case modeBucketPrefix:
		return m.theme.Muted.Render("step · bucket naming")
	case modePluralSubdomain:
		return m.theme.Muted.Render("step · onplural.sh")
	case modeSetupGit:
		return m.theme.Muted.Render("step · git repository")
	case modeSelectSCM:
		return m.theme.Muted.Render("step · scm provider")
	case modeSCMSetup:
		return m.theme.Muted.Render("scm · authenticate / create / clone")
	case modeAppDomain:
		return m.theme.Muted.Render("step · app domain")
	case modeAffirmDeploy:
		return m.theme.Muted.Render("Confirm deployment")
	case modeSelected:
		return m.headerSelected()
	case modeRunning:
		if m.cloudBYOK() {
			return m.theme.Muted.Render("preparing workspace…")
		}
		return m.theme.Muted.Render("generating workspace files…")
	case modeDone:
		return m.headerDone()
	case modeDeploying:
		return m.theme.Muted.Render("deploying…")
	case modeDeployCommit:
		return m.theme.Muted.Render("commit checkpoint")
	case modeComplete:
		return m.headerComplete()
	default:
		return m.theme.Muted.Render("Setup mode")
	}
}

func (m Model) headerConsoleLogin() string {
	if m.consoleTokenMode {
		return m.theme.Muted.Render("step · console token")
	}
	return m.theme.Muted.Render("step · console credentials")
}

func (m Model) headerSelected() string {
	if m.cloudInstance.Name != "" {
		return m.theme.Success.Render(m.cloudInstance.Name)
	}
	if m.provider.ID != "" {
		return m.theme.Success.Render(m.provider.ID)
	}
	return m.theme.Success.Render("ready")
}

func (m Model) headerDone() string {
	if m.runErr != nil {
		return m.theme.Danger.Render("failed")
	}
	if m.cloudBYOK() {
		return m.theme.Success.Render("prepared")
	}
	return m.theme.Success.Render("generated")
}

func (m Model) headerComplete() string {
	if m.deployErr != nil {
		return m.theme.Danger.Render("deploy failed")
	}
	return m.theme.Success.Render("deployed")
}

func (m Model) viewPlan(width, height int) (string, string) {
	lines := []string{
		m.theme.Success.Render("✓ Review your workspace settings"),
		"",
		"Mode         " + m.flow.Title,
		"Preflights   " + m.checksLabel(),
	}
	if !m.cloudBYOK() {
		lines = append(lines, "Bootstrap    "+m.bootstrapRef())
	}
	if m.cloudInstance.Name != "" {
		lines = append(lines, "Console      "+m.cloudInstance.Name)
		if m.cloudInstance.URL != "" {
			lines = append(lines, "             "+truncate(m.cloudInstance.URL, max(20, width-16)))
		}
	}
	if m.provider.Title != "" {
		lines = append(lines, "Provider     "+m.provider.Title+" ("+m.provider.ID+")")
	}
	if m.credSummary != "" {
		lines = append(lines, "Credentials  "+truncate(m.credSummary, max(20, width-16)))
	}
	if m.probeWarn != "" {
		for _, w := range strings.Split(m.probeWarn, "\n") {
			if strings.TrimSpace(w) != "" {
				lines = append(lines, m.theme.Danger.Render("Warning: "+truncate(w, max(20, width-12))))
			}
		}
	}
	if m.domainNote != "" {
		lines = append(lines, m.theme.Muted.Render("Domain setup ignored: "+truncate(m.domainNote, max(20, width-24))))
	}
	for _, field := range m.formFields {
		label := field.Label + strings.Repeat(" ", max(1, 12-len(field.Label)))
		lines = append(lines, label+" "+formValue(m.formValues, field.Key))
	}
	if !m.flow.Cloud {
		if m.bucketPrefix != "" {
			lines = append(lines, "Bucket       "+m.bucketPrefix)
		}
		if m.pluralDNS != "" {
			lines = append(lines, "Plural DNS   "+m.pluralDNS)
		}
	}
	switch {
	case m.scm.ID != "":
		scmLine := "SCM          " + m.scm.Title
		if m.scmRepo != "" {
			scmLine += " → " + m.scmRepo
		}
		lines = append(lines, scmLine)
	case m.alreadyInit:
		lines = append(lines, "Git          workspace.yaml present · init skipped")
	case m.inGitRepo:
		lines = append(lines, "Git          already inside a work tree")
	}
	domain := m.appDomain
	if domain == "" {
		domain = "(skipped)"
	}
	if !m.flow.DryRun {
		lines = append(lines, "App domain   "+domain)
	}
	// Reserve the command and next action even on a 24-row terminal.
	visible := height - 7
	command := m.cli(m.ignorePreflights)
	if len(lines)+5 <= visible {
		lines = append(lines, "", m.theme.Muted.Render("Equivalent CLI"), "  "+command, "")
	} else {
		if len(lines)+2 > visible {
			lines = append(lines[:visible-3], m.theme.Muted.Render("…"))
		}
		lines = append(lines, m.theme.Muted.Render("CLI  ")+command)
	}
	help := "enter generate · b branch/tag · esc back"
	if m.cloudBYOK() {
		help = "enter prepare workspace · esc back · ctrl+c quit"
	}
	if m.err != nil {
		lines = append(lines, m.theme.Danger.Render(m.err.Error()))
	} else {
		lines = append(lines, m.theme.Muted.Render(m.planNextHint()))
	}
	panelH := min(height-5, max(18, len(lines)+2))
	return page.Panel(m.theme, "Plan", lines, width, panelH, true), help
}

func (m Model) planNextHint() string {
	if m.cloudBYOK() {
		if m.flow.DryRun {
			return "Prepare the workspace only. The operator will not be installed."
		}
		return "Press Enter to review the Kubernetes context before installation."
	}
	return "Press Enter to download bootstrap and generate files without deploying."
}

func (m Model) bodyAndHelp(width, height int) (string, string) {
	switch m.mode {
	case modeBootstrapRef:
		return m.viewBootstrapRef(width)
	case modeQuotaCheck, modeQuotaReview:
		return m.viewQuotas(width, height)
	case modeSignIn, modeWorkspace:
		return m.viewStartup(width)
	case modeSelected:
		return m.viewPlan(width, height)
	case modeRunning:
		return m.viewGenerating(width, height)
	case modeDone:
		return m.viewGenerateDone(width, height)
	case modeDeploying:
		return m.viewDeploying(width, height)
	case modeDeployCommit:
		return m.viewDeployCommit(width, height)
	case modeComplete:
		return m.viewDeployComplete(width, height)
	case modeLoadInstances:
		return m.viewLoadInstances(width)
	case modeSelectInstance:
		return m.viewSelectInstance(width)
	case modeConsoleLogin:
		return m.viewConsoleLogin(width)
	case modeSetupGit:
		return m.viewSetupGit(width)
	case modeAffirmDeploy:
		return m.viewAffirmDeploy(width)
	case modeIgnoreContinue:
		return m.viewIgnoreContinue(width)
	case modeAlreadyInit:
		return m.viewAlreadyInit(width)
	case modeEnsuringInit:
		return m.viewEnsuringInit(width)
	case modeBucketPrefix:
		return m.viewBucketPrefix(width)
	case modePluralSubdomain:
		return m.viewPluralSubdomain(width)
	case modeRunPreflights:
		return m.viewRunPreflights(width)
	case modeSelectSCM:
		return m.viewSelectSCM(width)
	case modeSCMSetup:
		return m.viewSCMSetup(width)
	case modeAppDomain:
		return m.viewAppDomain(width)
	case modeProbing:
		return m.viewProbing(width)
	case modeProviderForm:
		return m.formView(width)
	case modeSelectProvider:
		return m.viewSelectProvider(width)
	case modeIgnorePreflights:
		return m.viewIgnorePreflights(width)
	default:
		return m.viewSelectFlow(width)
	}
}

func (m Model) viewGenerating(width, height int) (string, string) {
	panelH, logN := logPanelBudget(height, 4)
	title, status := "Generating", "Generating workspace files…"
	detail := "Downloading pluralsh/bootstrap @ " + m.bootstrapRef()
	if m.cloudBYOK() {
		title, status = "Cloud BYOK", "Preparing the workspace…"
		detail = "Finding the management cluster in your Console."
	} else if m.flow.DryRun {
		status = "Generating files without deploying."
	}
	lines := make([]string, 0, 4+logN)
	lines = append(lines, m.spinner.View()+" "+m.theme.Muted.Render(status), "", m.theme.Muted.Render(detail), "")
	lines = append(lines, m.opLogLines(logN, width)...)
	return page.Panel(m.theme, title, lines, width, panelH, true), "↑/↓ · pgup/pgdn scroll · end follow"
}

func (m Model) operatorContext(width int) string {
	target := formValue(m.formValues, "cluster")
	if m.operator != nil {
		target = m.operator.Context
	}
	return "Kubernetes context  " + ansi.Truncate(ansi.Strip(target), max(1, width-24), "…")
}

func (m Model) viewGenerateDone(width, height int) (string, string) {
	panelH, logN := logPanelBudget(height, resultHeaderLines)
	lines := []string{}
	title, failure := "Generate complete", "Generate failed — scroll logs below, then esc to Plan"
	if m.cloudBYOK() {
		title, failure = "Cloud BYOK", "Workspace preparation failed — esc to Plan"
	}
	switch {
	case m.runErr != nil:
		lines = append(lines,
			m.theme.Danger.Render(failure),
			m.theme.Muted.Render("The full error is at the end of the log. Use PgUp and PgDn to scroll."),
			"",
		)
	case m.flow.DryRun:
		lines = append(lines,
			m.theme.Success.Render("✓ Dry-run finished without deploying."),
			m.theme.Muted.Render("Scroll logs below · esc returns to Plan"),
			"",
		)
	case m.cloudBYOK():
		lines = append(lines, m.theme.Success.Render("✓ Workspace ready"), m.operatorContext(width),
			m.theme.Muted.Render("Press Enter to install the deployment operator on this cluster."))
	case !m.flow.Cloud:
		lines = append(lines,
			m.theme.Success.Render("✓ Finished generating the repo"),
			m.theme.Muted.Render("Review the Terraform and Helm files before confirming deployment."),
			"",
		)
	default:
		lines = append(lines,
			m.theme.Success.Render("✓ Finished generating the repo"),
			m.theme.Muted.Render(m.deployHint()),
			"",
		)
	}
	lines = append(lines, m.opLogExportHint(width))
	lines = append(lines, m.opLogScrollHint(width, logN))
	lines = append(lines, m.opLogLines(logN, width)...)
	help := "↑/↓ scroll · e export · esc plan"
	if m.runErr == nil && !m.flow.DryRun {
		logKeys := "↑/↓ scroll · e export · "
		if width < 90 {
			logKeys = "↑/↓ · e · "
		}
		switch {
		case m.cloudBYOK():
			help = logKeys + "enter install operator · esc plan"
		case !m.flow.Cloud:
			help = logKeys + "enter review deployment · esc plan"
		case m.needsQuotas():
			help = logKeys + "enter check quotas · esc plan"
		default:
			help = logKeys + "enter deploy · esc plan"
		}
	}
	return page.Panel(m.theme, title, lines, width, panelH, true), help
}

func (m Model) viewDeploying(width, height int) (string, string) {
	panelH, logN := logPanelBudget(height, 4)
	status := "Running Deploy (terraform / import / apps)…"
	detail := "Terraform output streams below. Commit is prompted after mgmt apply."
	if m.cloudBYOK() {
		status, detail = "Installing the deployment operator…", m.operatorContext(width)
	}
	lines := make([]string, 0, 4+logN)
	lines = append(lines,
		m.spinner.View()+" "+m.theme.Muted.Render(status),
		"",
		m.theme.Muted.Render(detail),
		"",
	)
	lines = append(lines, m.opLogLines(logN, width)...)
	return page.Panel(m.theme, "Deploying", lines, width, panelH, true), "↑/↓ · pgup/pgdn scroll · end follow"
}

func (m Model) viewDeployCommit(width, height int) (string, string) {
	panelH, logN := logPanelBudget(height, 6)
	lines := make([]string, 0, 6+logN)
	lines = append(lines,
		m.theme.Muted.Render("==> Enter a commit message to push your configuration"),
		m.theme.Muted.Render("The management cluster infrastructure is ready."),
		"",
		"› Message",
		"  "+m.formInput.View(),
		"",
	)
	lines = append(lines, m.opLogLines(logN, width)...)
	return page.Panel(m.theme, "Commit", lines, width, panelH, true), "enter continue · esc skip commit"
}

func (m Model) viewDeployComplete(width, height int) (string, string) {
	panelH, logN := logPanelBudget(height, resultHeaderLines)
	title := "Deploy complete"
	lines := []string{}
	switch {
	case m.deployErr != nil:
		title = "Deploy failed"
		lines = append(lines,
			m.theme.Danger.Render("Deployment stopped. Resources may already exist."),
			m.theme.Muted.Render("The full error is at the end of the log. Use PgUp and PgDn to scroll."),
			"",
		)
	case m.cloudBYOK():
		lines = append(lines,
			m.theme.Success.Render("✓ Deployment operator installed"),
			m.theme.Muted.Render("Configure IAM permissions for the service account"),
			"plrl-deploy-operator/stacks",
		)
	default:
		lines = append(lines,
			m.theme.Success.Render("✓ Finished setting up your management cluster!"),
			m.theme.Muted.Render("Scroll logs below · esc back"),
			"",
		)
	}
	lines = append(lines, m.opLogExportHint(width))
	lines = append(lines, m.opLogScrollHint(width, logN))
	lines = append(lines, m.opLogLines(logN, width)...)
	return page.Panel(m.theme, title, lines, width, panelH, true), "↑/↓ scroll · e export · esc back"
}

func (m Model) viewLoadInstances(width int) (string, string) {
	lines := []string{
		"Mode  " + m.flow.Title,
		"",
		m.spinner.View() + " " + m.theme.Muted.Render("Fetching Console instances…"),
		m.theme.Muted.Render("Looking for Consoles available to your Plural account."),
	}
	return page.Panel(m.theme, "Plural Cloud", lines, width, 10, true), "esc cancel"
}

func (m Model) viewSelectInstance(width int) (string, string) {
	lines := []string{
		m.theme.Muted.Render("Choose the Console for your management cluster."),
		m.theme.Muted.Render("You will need a Console access token."),
		"",
	}
	lines = append(lines, m.instanceLines(width)...)
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	help := "↑/↓ · 1–n · enter · esc back"
	return page.Panel(m.theme, "Console instance", lines, width, 14, true), help
}

func (m Model) viewConsoleLogin(width int) (string, string) {
	if m.consoleTokenMode {
		lines := []string{
			"Instance  " + m.cloudInstance.Name,
			m.theme.Muted.Render("          " + truncate(m.cloudInstance.URL, max(20, width-12))),
			"",
			m.theme.Muted.Render("Enter your console access token (plural cd login)."),
			"",
			"› Token",
			"  " + m.formInput.View(),
		}
		if m.err != nil {
			lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
		}
		return page.Panel(m.theme, "Console login", lines, width, 14, true), "enter continue · esc back"
	}
	priorURL, _ := m.readPriorConsole()
	lines := []string{
		"Instance  " + m.cloudInstance.Name,
		m.theme.Muted.Render("          " + truncate(m.cloudInstance.URL, max(20, width-12))),
		"",
		m.theme.Muted.Render(fmt.Sprintf("You've already configured your console at %s,", truncate(priorURL, max(24, width-8)))),
		m.theme.Muted.Render("continue using those credentials?"),
		m.theme.Muted.Render("Choose No to enter a different token."),
		"",
	}
	lines = append(lines, m.consoleCredLines(width)...)
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	return page.Panel(m.theme, "Console credentials", lines, width, 14, true), "↑/↓ · y/n · enter · esc back"
}

func (m Model) viewSetupGit(width int) (string, string) {
	lines := []string{}
	if m.probeWarn != "" {
		lines = append(lines,
			m.theme.Muted.Render("You chose to continue despite failed permission checks."),
			m.theme.Muted.Render("Deployment may fail until you resolve the warning."),
			m.theme.Danger.Render("Warning: "+truncate(strings.Split(m.probeWarn, "\n")[0], max(20, width-12))),
			"",
		)
	}
	if m.inGitRepo {
		lines = append(lines,
			m.theme.Muted.Render("This directory is already in a Git repository."),
			m.theme.Muted.Render("Continue setting up your workspace?"),
			"",
		)
	} else {
		lines = append(lines,
			m.theme.Muted.Render(upbridge.SetupGitPrompt),
			m.theme.Muted.Render("Choose Yes to connect a Git provider and create a repository."),
			"",
		)
	}
	lines = append(lines, m.setupGitLines(width)...)
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	help := "↑/↓ · y/n · enter · esc back"
	return page.Panel(m.theme, "Git repository", lines, width, 16, true), help
}

func (m Model) viewAffirmDeploy(width int) (string, string) {
	options := m.affirmDeployLines(width)
	if m.cloudBYOK() {
		lines := make([]string, 0, 5+len(options))
		lines = append(lines, m.operatorContext(width), "Console             "+m.cloudInstance.Name, "",
			"A deployment operator is already installed. Replace it?", "")
		lines = append(lines, options...)
		return page.Panel(m.theme, "Replace deployment operator?", lines, width, 14, true), "↑/↓ · y/n · enter · esc keep existing"
	}
	lines := make([]string, 0, 6+len(options))
	lines = append(lines,
		"Provider    "+m.provider.Title,
		"Cluster     "+formValue(m.formValues, "cluster"),
		"",
		"Are you ready to set up your management cluster?",
		m.theme.Muted.Render(m.deployHint()),
		"",
	)
	lines = append(lines, options...)
	return page.Panel(m.theme, "Confirm deployment", lines, width, 14, true), "↑/↓ · y/n · enter · esc generation logs"
}

func (m Model) viewIgnoreContinue(width int) (string, string) {
	lines := []string{
		m.theme.Muted.Render("You chose to continue despite failed permission checks."),
		m.theme.Muted.Render("Deployment may fail until you resolve the warning."),
		"",
		m.theme.Danger.Render("Warning: " + truncate(m.probeWarn, max(20, width-12))),
		"",
		"Mode         " + m.flow.Title,
		"Provider     " + m.provider.Title,
		"Preflights   " + yesNoLabel(true),
		"",
		m.theme.Muted.Render("Press enter to continue."),
		m.theme.Muted.Render("Review your configuration before proceeding."),
	}
	return page.Panel(m.theme, "Continuing with warning", lines, width, 14, true), "enter continue · esc back"
}

func (m Model) viewAlreadyInit(width int) (string, string) {
	lines := []string{
		m.theme.Success.Render("Found an existing workspace.yaml."),
		"",
		m.theme.Muted.Render("Setup will reuse the provider and cluster settings in this file."),
		m.theme.Muted.Render("Review the existing workspace before continuing."),
		"",
		"Mode         " + m.flow.Title,
		"Provider     " + m.provider.Title + " (" + m.provider.ID + ")",
	}
	if cluster := formValue(m.formValues, "cluster"); cluster != "" {
		lines = append(lines, "Cluster      "+cluster)
	}
	if m.pluralDNS != "" {
		lines = append(lines, "Plural DNS   "+m.pluralDNS)
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	return page.Panel(m.theme, "Already initialized", lines, width, 14, true), "enter continue · esc back"
}

func (m Model) viewEnsuringInit(width int) (string, string) {
	detail := "Checking Plural DNS, the Git branch and .gitignore."
	if m.flow.DryRun {
		detail = "Checking the Git branch and .gitignore. DNS registration is skipped."
	}
	lines := []string{
		m.spinner.View() + " " + m.theme.Muted.Render("Checking workspace…"),
		m.theme.Muted.Render(detail),
	}
	return page.Panel(m.theme, "Workspace check", lines, width, 10, true), "please wait"
}

func (m Model) viewBucketPrefix(width int) (string, string) {
	lines := []string{
		m.theme.Muted.Render(upbridge.BucketPrefixPrompt),
		m.theme.Muted.Render("This prefix identifies your workspace storage bucket."),
		"",
		"› Prefix",
		"  " + m.formInput.View(),
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	return page.Panel(m.theme, "Bucket naming", lines, width, 12, true), "enter · esc back"
}

func (m Model) viewPluralSubdomain(width int) (string, string) {
	hint := "Press Enter to register this subdomain with Plural."
	if m.flow.DryRun {
		hint = "Dry run uses this subdomain locally and skips DNS registration."
	}
	lines := []string{
		m.theme.Muted.Render(upbridge.PluralSubdomainPrompt),
		m.theme.Muted.Render(hint),
		"",
		"› Subdomain",
		"  " + m.formInput.View(),
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	return page.Panel(m.theme, "Plural DNS", lines, width, 12, true), "enter · esc back"
}

func (m Model) viewRunPreflights(width int) (string, string) {
	lines := []string{
		"Provider  " + m.provider.Title,
		"",
		m.spinner.View() + " " + m.theme.Muted.Render("Checking provider permissions…"),
		m.theme.Muted.Render("Checking access to the resources required for setup."),
	}
	return page.Panel(m.theme, "Preflight checks", lines, width, 10, true), "esc cancel"
}

func (m Model) viewSelectSCM(width int) (string, string) {
	lines := make([]string, 0, 3+len(m.scms))
	lines = append(lines,
		m.theme.Muted.Render("Select a Git provider for your repository."),
		m.theme.Muted.Render("Choose where to host the new repository."),
		"",
	)
	lines = append(lines, m.scmLines(width)...)
	help := "↑/↓ · 1–3 / letter · enter · esc git"
	return page.Panel(m.theme, "SCM provider", lines, width, 12, true), help
}

func (m Model) viewSCMSetup(width int) (string, string) {
	lines := []string{
		"SCM  " + m.scm.Title,
		"",
		m.spinner.View() + " " + m.theme.Muted.Render("Device login · create repo · clone…"),
		m.theme.Muted.Render("Terminal released for GitHub/GitLab/Bitbucket oauth (same as plural up)."),
		m.theme.Muted.Render("Follow the one-time code prompt in the terminal, then return here."),
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	return page.Panel(m.theme, "SCM setup", lines, width, 12, true), "wait for browser / device flow"
}

func (m Model) viewAppDomain(width int) (string, string) {
	lines := []string{
		m.theme.Muted.Render("Application domain (askAppDomain)."),
		m.theme.Muted.Render("None / empty skips — same as plural up."),
		"",
	}
	if len(m.domainOpts) == 0 && m.err == nil {
		// still loading select options, or free-text mode after load
		if m.formInput.Focused() {
			lines = append(lines, "› Domain")
			lines = append(lines, "  "+m.formInput.View())
		} else {
			lines = append(lines, m.spinner.View()+" "+m.theme.Muted.Render("Fetching DNS zones…"))
		}
	} else if m.domainIsSelect() {
		lines = append(lines, "› Select hosted / DNS zone")
		start, end := optionWindow(m.optionCursor, len(m.domainOpts), 8)
		for j := start; j < end; j++ {
			mark := "  "
			style := m.theme.Muted
			if j == m.optionCursor {
				mark = "• "
				style = m.theme.Title
			}
			lines = append(lines, "  "+style.Render(mark+truncate(m.domainOpts[j], max(12, width-8))))
		}
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	help := "enter confirm · esc back"
	if m.domainIsSelect() {
		help = "↑/↓ · enter · esc back"
	}
	return page.Panel(m.theme, "App domain", lines, width, 16, true), help
}

func (m Model) viewProbing(width int) (string, string) {
	lines := []string{
		"Provider  " + m.provider.Title,
		"",
		m.spinner.View() + " " + m.theme.Muted.Render("Checking credentials and fetching regions…"),
		m.theme.Muted.Render("This may take a few seconds."),
	}
	return page.Panel(m.theme, "Provider setup", lines, width, 10, true), "esc cancel"
}

func (m Model) checksLabel() string {
	if m.flow.DryRun {
		return "skipped for dry-run"
	}
	return yesNoLabel(m.ignorePreflights)
}

func providerHint(id string) string {
	switch id {
	case "aws":
		return "Check your AWS profile or run aws sso login."
	case "azure":
		return "Run az login and select a subscription."
	case "gcp":
		return "Run gcloud auth application-default login."
	default:
		return "Check your provider settings."
	}
}

func (m Model) viewSelectProvider(width int) (string, string) {
	intro := make([]string, 0, 7+8)
	intro = append(intro,
		"Mode         "+m.flow.Title,
		"Preflights   "+m.checksLabel(),
		m.theme.Muted.Render("             "+m.cli(m.ignorePreflights)),
		"",
		m.theme.Muted.Render("Choose a cloud provider or use an existing Kubernetes cluster."),
		m.theme.Muted.Render("Cloud providers require credentials before setup."),
		"",
	)
	intro = append(intro, m.providerLines(width)...)
	if m.err != nil {
		intro = append(intro, "", m.theme.Danger.Render("Could not verify "+m.provider.Title+" access. Select the provider again to retry."))
		intro = append(intro, m.theme.Muted.Render(providerHint(m.provider.ID)))
	}
	help := "↑/↓ select · 1–4 / letter · enter · esc back"
	if width < 100 {
		help = "↑/↓ · enter · esc back"
	}
	return page.Panel(m.theme, "Cloud provider", intro, width, 16, true), help
}

func (m Model) viewIgnorePreflights(width int) (string, string) {
	intro := make([]string, 0, 7+4)
	intro = append(intro,
		"Mode  "+m.flow.Title,
		m.theme.Muted.Render("      "+m.cli(false)),
		"",
		m.theme.Muted.Render("Check permissions now and cloud quotas before deployment?"),
		m.theme.Muted.Render("Ignore warns on permissions and skips quota checks."),
		m.theme.Muted.Render("Credentials and Git are still required. BYOK has no cloud quotas."),
		"",
	)
	intro = append(intro, m.ignoreLines(width)...)
	help := "↑/↓ select · 1/r run · 2/i ignore · enter · esc back"
	if width < 100 {
		help = "↑/↓ · enter · esc back"
	}
	return page.Panel(m.theme, "Preflight checks", intro, width, 14, true), help
}

func (m Model) viewSelectFlow(width int) (string, string) {
	intro := make([]string, 0, 5+len(m.flows))
	intro = append(intro,
		m.theme.Muted.Render("Sets up your repository and an initial management cluster."),
		m.theme.Muted.Render("All modes start with Plural sign-in. Cloud also needs a Console."),
		"",
	)
	intro = append(intro, m.flowLines(width)...)
	intro = append(intro, "", m.theme.Muted.Render("Bootstrap   pluralsh/bootstrap @ ")+m.theme.Title.Render(m.bootstrapRef()))
	help := "↑/↓ select · 1–4 / letter · enter · b branch/tag · esc welcome"
	if width < 100 {
		help = "↑/↓ · enter · b branch/tag · esc welcome"
	}
	return page.Panel(m.theme, "Setup mode", intro, width, 14, true), help
}

func (m Model) formView(width int) (string, string) {
	lines := []string{
		"Provider  " + m.provider.Title,
	}
	if m.credSummary != "" {
		lines = append(lines, m.theme.Muted.Render("          "+truncate(m.credSummary, max(24, width-12))))
	} else {
		lines = append(lines, m.theme.Muted.Render("          Enter your provider settings."))
	}
	if m.probeWarn != "" {
		lines = append(lines, m.theme.Danger.Render("⚠ "+truncate(m.probeWarn, max(24, width-4))))
	}
	lines = append(lines, "")

	for i, field := range m.formFields {
		cursor := "  "
		active := i == m.formIndex
		if active {
			cursor = "› "
		}
		if active && m.currentIsSelect() {
			lines = append(lines, cursor+field.Label)
			opts := field.Options
			start, end := optionWindow(m.optionCursor, len(opts), 6)
			for j := start; j < end; j++ {
				mark := "  "
				style := m.theme.Muted
				if j == m.optionCursor {
					mark = "• "
					style = m.theme.Title
				}
				lines = append(lines, "  "+style.Render(mark+truncate(opts[j], max(12, width-8))))
			}
			if start > 0 || end < len(opts) {
				lines = append(lines, m.theme.Muted.Render(fmt.Sprintf("  (%d/%d)", m.optionCursor+1, len(opts))))
			}
			continue
		}
		if active {
			lines = append(lines, cursor+field.Label)
			lines = append(lines, "  "+m.formInput.View())
			continue
		}
		val := formValue(m.formValues, field.Key)
		lines = append(lines, cursor+field.Label+"  "+m.theme.Muted.Render(truncate(val, max(8, width-24))))
	}
	if m.err != nil {
		lines = append(lines, "", m.theme.Danger.Render(m.err.Error()))
	}
	help := "↑/↓ · enter next/done · esc providers"
	if m.alreadyInit && m.cloudBYOK() {
		help = "enter use local kubeconfig · esc workspace"
	} else if m.currentIsSelect() {
		help = "↑/↓ options · enter select · esc providers"
	}
	return page.Panel(m.theme, "Provider setup", lines, width, 18, true), help
}

func optionWindow(cursor, total, size int) (int, int) {
	if total <= size {
		return 0, total
	}
	start := cursor - size/2
	if start < 0 {
		start = 0
	}
	end := start + size
	if end > total {
		end = total
		start = end - size
	}
	return start, end
}

func (m Model) flowLines(width int) []string {
	lines := make([]string, 0, len(m.flows))
	for i, f := range m.flows {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		left := fmt.Sprintf("%d  %s   %-14s  %s", i+1, flowShortcut(f.ID), f.Title, f.Blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) ignoreLines(width int) []string {
	opts := ignorePreflightOptions()
	lines := make([]string, 0, len(opts))
	for i, opt := range opts {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		check := "[ ]"
		if i == m.cursor {
			check = "[x]"
		}
		shortcut := "r"
		if opt.value {
			shortcut = "i"
		}
		left := fmt.Sprintf("%s %s   %-10s  %s", check, shortcut, opt.title, opt.blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) setupGitLines(width int) []string {
	opts := m.gitAffirmOptions()
	lines := make([]string, 0, len(opts))
	for i, opt := range opts {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		check := "[ ]"
		if i == m.cursor {
			check = "[x]"
		}
		shortcut := "y"
		if !opt.value {
			shortcut = "n"
		}
		left := fmt.Sprintf("%s %s   %-4s  %s", check, shortcut, opt.title, opt.blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) consoleCredLines(width int) []string {
	priorURL, _ := m.readPriorConsole()
	opts := consoleCredOptions(priorURL)
	lines := make([]string, 0, len(opts))
	for i, opt := range opts {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		check := "[ ]"
		if i == m.cursor {
			check = "[x]"
		}
		shortcut := "y"
		if !opt.value {
			shortcut = "n"
		}
		left := fmt.Sprintf("%s %s   %-4s  %s", check, shortcut, opt.title, opt.blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) instanceLines(width int) []string {
	lines := make([]string, 0, len(m.instances))
	start, end := optionWindow(m.cursor, len(m.instances), 8)
	for i := start; i < end; i++ {
		inst := m.instances[i]
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		left := fmt.Sprintf("%d   %-20s  %s", i+1, inst.Name, truncate(inst.URL, max(12, width-28)))
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) affirmDeployLines(width int) []string {
	opts := m.affirmDeployOptions()
	lines := make([]string, 0, len(opts))
	for i, opt := range opts {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		check := "[ ]"
		if i == m.cursor {
			check = "[x]"
		}
		shortcut := "y"
		if !opt.value {
			shortcut = "n"
		}
		left := fmt.Sprintf("%s %s   %-4s  %s", check, shortcut, opt.title, opt.blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) scmLines(width int) []string {
	lines := make([]string, 0, len(m.scms))
	for i, s := range m.scms {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		left := fmt.Sprintf("%d  %s   %-10s  %s", i+1, scmShortcut(s.ID), s.Title, s.Blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

func (m Model) providerLines(width int) []string {
	lines := make([]string, 0, len(m.providers))
	for i, p := range m.providers {
		cursor := "  "
		if i == m.cursor {
			cursor = "› "
		}
		left := fmt.Sprintf("%d  %s   %-6s  %s", i+1, providerShortcut(p.ID), p.Title, p.Blurb)
		var row string
		if i == m.cursor {
			row = cursor + m.theme.Title.Render(left)
		} else {
			row = cursor + m.theme.Body.Render(left)
		}
		lines = append(lines, ansi.Truncate(row, max(1, width-2), "…"))
	}
	return lines
}

// Three result lines, the export path and the scroll position.
const resultHeaderLines = 5

// Keep the full error outside the bounded streaming buffer. The runner can
// return multiline diagnostics that were never written to stdout or stderr.
func (m Model) opLogRows(width int) (rows []string, errorStart int) {
	rows = wrapOpLog(m.opLog, width)
	errorStart = len(rows)
	var err error
	switch m.mode {
	case modeDone:
		err = m.runErr
	case modeComplete:
		err = m.deployErr
	}
	if err != nil {
		message := strings.ReplaceAll(ansi.Strip(err.Error()), "\r", "")
		rows = append(rows, wrapOpLog(strings.Split(strings.TrimSpace(message), "\n"), width)...)
	}
	return rows, errorStart
}

func (m Model) opLogLines(limit, width int) []string {
	if limit <= 0 {
		limit = 12
	}
	wrapped, errorStart := m.opLogRows(width)
	if len(wrapped) == 0 {
		return []string{m.theme.Muted.Render("Waiting for output…")}
	}
	start := m.opLogStart(limit, len(wrapped))
	end := start + limit
	if end > len(wrapped) {
		end = len(wrapped)
	}
	out := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		style := m.theme.Muted
		if i >= errorStart {
			style = m.theme.Danger
		}
		out = append(out, style.Render(wrapped[i]))
	}
	return out
}

// opLogInnerWidth is the text width inside a page.Panel (borders + padding).
func opLogInnerWidth(panelWidth int) int {
	return max(20, panelWidth-4)
}

func wrapOpLog(lines []string, width int) []string {
	maxW := opLogInnerWidth(width)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			out = append(out, "")
			continue
		}
		out = append(out, strings.Split(ansi.Wrap(line, maxW, ""), "\n")...)
	}
	return out
}

func opLogContentWidth(termWidth int) int {
	if termWidth <= 0 {
		termWidth = page.DefaultWidth
	}
	return page.ContentWidth(termWidth)
}

func (m Model) opLogStart(limit, total int) int {
	if total == 0 {
		return 0
	}
	maxStart := max(0, total-limit)
	if m.opLogFollow {
		return maxStart
	}
	if m.opLogY < 0 {
		return 0
	}
	if m.opLogY > maxStart {
		return maxStart
	}
	return m.opLogY
}

func (m Model) opLogScrollHint(width, limit int) string {
	wrapped, _ := m.opLogRows(width)
	if len(wrapped) == 0 {
		return m.theme.Muted.Render("No log lines captured.")
	}
	start := m.opLogStart(limit, len(wrapped))
	end := min(len(wrapped), start+limit)
	label := fmt.Sprintf("Logs  %d–%d / %d", start+1, end, len(wrapped))
	if m.opLogFollow {
		label += "  · following"
	}
	return m.theme.Muted.Render(ansi.Truncate(label, max(1, width-4), "…"))
}

func (m Model) opLogExportHint(width int) string {
	if m.logExportErr != nil {
		return m.theme.Danger.Render(ansi.Truncate("Could not save logs: "+m.logExportErr.Error()+" · e retry", max(1, width-4), "…"))
	}
	if m.logExportPath != "" {
		return m.theme.Muted.Render(ansi.Truncate("Saved "+m.logExportPath+" · e to save again", max(1, width-4), "…"))
	}
	return m.theme.Muted.Render("e exports full logs to a file (ctrl+c quits the TUI)")
}

// logPanelBudget sizes the streaming log panel to fill most of the terminal.
// chrome is the number of intro lines above the log (excluding panel borders).
func logPanelBudget(termHeight, chrome int) (panelHeight, logLines int) {
	// header (2) + blank (1) + help (1) + min separation (2)
	panelHeight = termHeight - 6
	if panelHeight < 18 {
		panelHeight = 18
	}
	if chrome < 0 {
		chrome = 0
	}
	logLines = max(1, panelHeight-2-chrome)
	return panelHeight, logLines
}
