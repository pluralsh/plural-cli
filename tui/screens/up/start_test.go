package up

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/pluralsh/plural-cli/pkg/bridge"
	"github.com/pluralsh/plural-cli/pkg/config"
)

type fakeAppAccess struct {
	profile config.Config
	opened  bool
}

func (a *fakeAppAccess) ActiveApp(context.Context) (config.Config, error) { return a.profile, nil }
func (a *fakeAppAccess) BeginDeviceLogin(context.Context, string) (bridge.DeviceAuthorization, error) {
	return bridge.DeviceAuthorization{LoginURL: "https://example.test/approve", DeviceToken: "hidden-device-code"}, nil
}
func (a *fakeAppAccess) CompleteDeviceLogin(ctx context.Context, _ string, _ bridge.DeviceAuthorization, endpoint string) (bridge.Profile, error) {
	if err := ctx.Err(); err != nil {
		return bridge.Profile{}, err
	}
	a.profile = config.Config{Token: "new-token", Email: "new@example.test", Endpoint: endpoint}
	return bridge.Profile{Email: a.profile.Email, Endpoint: endpoint}, nil
}

func setupStartup(t *testing.T, m *Model) {
	t.Helper()
	access := m.start.access.(*fakeAppAccess)
	access.profile = config.Config{Email: "demo@example.test", Token: "demo-token"}
	m.start.verify = func(_ context.Context, conf config.Config) (string, error) { return conf.Email, nil }
	m.start.check = func(context.Context, bool, bool) error { return nil }
	m.start.openURL = func(link string) error { access.opened = link == "https://example.test/approve"; return nil }
	config.SetConfig(&config.Config{})
	t.Cleanup(func() { config.SetConfig(nil) })
}

func startupKey(t *testing.T, m Model, k rune) Model {
	t.Helper()
	key := tea.KeyPressMsg{Code: k}
	if k != tea.KeyEnter && k != tea.KeyEsc {
		key.Text = string(k)
	}
	m, cmd := m.Update(key)
	for m.start.pending != nil && (m.mode == modeSignIn || m.mode == modeWorkspace) {
		if cmd == nil {
			t.Fatalf("missing command in startup mode %d", m.mode)
		}
		m, cmd = m.Update(cmd())
	}
	return m
}

func chooseMode(t *testing.T, m Model, k rune) Model {
	t.Helper()
	m = startupKey(t, m, k)
	if m.mode != modeSignIn || !strings.Contains(m.View(80, 24), "demo@example.test") {
		t.Fatalf("missing profile confirmation: %s", m.View(80, 24))
	}
	return startupKey(t, m, tea.KeyEnter)
}

func TestAllModesRequireAppLogin(t *testing.T) {
	for _, k := range "scdx" {
		t.Run(string(k), func(t *testing.T) {
			m := testModel(t)
			access := m.start.access.(*fakeAppAccess)
			access.profile = config.Config{}
			m = startupKey(t, m, k)
			if m.mode != modeSignIn || !strings.Contains(m.View(80, 24), "enter sign in") {
				t.Fatalf("missing sign-in: %s", m.View(80, 24))
			}
			m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m, cmd = m.Update(cmd())
			view := m.View(80, 24)
			if !strings.Contains(view, "https://example.test/approve") || strings.Contains(view, "hidden-device-code") {
				t.Fatalf("bad device prompt: %s", view)
			}
			m, _ = m.Update(cmd())
			if !access.opened || config.Read().Token != "new-token" {
				t.Fatal("device sign-in did not activate profile")
			}
			expected := modeIgnorePreflights
			if m.flow.Cloud {
				expected = modeLoadInstances
			} else if m.flow.DryRun {
				expected = modeWorkspace
			}
			if m.mode != expected {
				t.Fatalf("after login: %d want %d", m.mode, expected)
			}
			m.start.stop()
		})
	}
}

func TestCancelLoginRejectsLateCompletion(t *testing.T) {
	m := testModel(t)
	m = startupKey(t, m, 's')
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	m, cmd = m.Update(cmd())
	pending := m.start.pending
	m = startupKey(t, m, tea.KeyEsc)
	if pending.Err() == nil {
		t.Fatal("pending device login was not cancelled")
	}
	m, _ = m.Update(cmd())
	if m.mode != modeSignIn || m.start.loginURL != "" || m.err != nil || config.Read().Token != "" {
		t.Fatal("canceled login changed the active profile")
	}
}

func TestBadProfileAndCloudFailureAreVisible(t *testing.T) {
	m := testModel(t)
	m.start.verify = func(context.Context, config.Config) (string, error) { return "", errors.New("unauthenticated") }
	m = chooseMode(t, m, 'c')
	if m.mode != modeSignIn || !strings.Contains(m.View(80, 24), "Could not verify") {
		t.Fatal(m.View(80, 24))
	}
	m.instanceLister = fakeInstanceLister{err: errors.New("unauthenticated")}
	m = startupKey(t, m, 'n')
	m = drainInstances(t, m)
	if m.mode != modeSignIn || !strings.Contains(m.View(80, 24), "Could not load Console instances") || config.Read().Token != "" {
		t.Fatal(m.View(80, 24))
	}
}

func TestWorkspaceBeforeProviderAndRetry(t *testing.T) {
	m := testModel(t)
	calls := 0
	m.start.check = func(_ context.Context, dry, ignore bool) error {
		if !dry || ignore {
			t.Fatalf("wrong options dry=%t ignore=%t", dry, ignore)
		}
		calls++
		if calls == 1 {
			return errors.New("no Git repository")
		}
		return nil
	}
	m = chooseMode(t, m, 'd')
	if m.mode != modeWorkspace || !strings.Contains(m.View(80, 24), "No Git repository") {
		t.Fatal(m.View(80, 24))
	}
	m = startupKey(t, m, tea.KeyEnter)
	if m.mode != modeSelectProvider || calls != 2 {
		t.Fatalf("retry failed: %v", m.err)
	}
	m.prober = fakeProber{preflightErr: errors.New("should skip IAM")}
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = drainProbe(t, m, cmd)
	m.formInput.SetValue("demo")
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode != modeBucketPrefix {
		t.Fatalf("dry run attempted provider permission checks, mode %d", m.mode)
	}
}

func TestBYOKKubeconfigAndPassword(t *testing.T) {
	m := chooseMode(t, testModel(t), 's')
	m = startupKey(t, m, 'r')
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	m = drainProbe(t, m, cmd)
	m.formInput.SetValue("demo")
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	file := filepath.Join(t.TempDir(), "kubeconfig")
	m.formInput.SetValue(file)
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.currentFieldKey() != "kubeconfig" || !strings.Contains(m.View(80, 24), "readable") {
		t.Fatal(m.View(80, 24))
	}
	if err := os.WriteFile(file, []byte("apiVersion: v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.currentFieldKey() != "database" {
		t.Fatal(m.View(80, 24))
	}
	m.formInput.SetValue("postgres://user:dummy-password@localhost/db")
	for _, stage := range []string{"editing", "inactive", "plan"} {
		if stage == "inactive" {
			m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		}
		if stage == "plan" {
			m.mode = modeSelected
		}
		if strings.Contains(m.View(120, 32), "dummy-password") {
			t.Fatalf("database secret rendered during %s", stage)
		}
	}
}

func TestCloudBYOKOmitsSelfHostedFields(t *testing.T) {
	m := finishCloudToProvider(t, chooseMode(t, testModel(t), 'x'))
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	m = drainProbe(t, m, cmd)
	if len(m.formFields) != 2 || strings.Contains(m.View(80, 24), "Console DB") {
		t.Fatal(m.View(80, 24))
	}
	m.formInput.SetValue("cluster")
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	file := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(file, []byte("apiVersion: v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m.formInput.SetValue(file)
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode != modeSelected {
		t.Fatalf("expected dry-run plan: %s", m.View(80, 24))
	}
}
