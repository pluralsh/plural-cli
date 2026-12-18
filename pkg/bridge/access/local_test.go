package access

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pluralsh/plural-cli/pkg/config"
)

func TestLocalAccessRepositoryImportsLegacyProfilesOnce(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".plural")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy := "apiVersion: platform.plural.sh/v1alpha1\nkind: Config\nmetadata:\n  name: personal\nspec:\n  email: dev@example.com\n  endpoint: app.plural.sh\n  token: legacy-secret\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	credentials := &memoryCredentials{}
	repository := NewLocalRepository(home, credentials)
	state, err := repository.Load(t.Context())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(state.Profiles) != 1 || state.ActiveProfileID == "" {
		t.Fatalf("state = %#v", state)
	}
	if credentials.values[state.ActiveProfileID] != "legacy-secret" {
		t.Fatal("legacy secret was not moved to credential storage")
	}
	contents, err := os.ReadFile(filepath.Join(dir, accessRegistryName))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) == "" || containsSecret(string(contents), "legacy-secret") {
		t.Fatalf("registry contains secret:\n%s", contents)
	}
	if err := os.Remove(filepath.Join(dir, "config.yml")); err != nil {
		t.Fatal(err)
	}
	state, err = repository.Load(t.Context())
	if err != nil || len(state.Profiles) != 1 {
		t.Fatalf("second Load() = %#v, %v", state, err)
	}
}

func TestNewCLILoginCanBeSelectedWithoutReplacingActiveProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := t.Context()
	credentials := &memoryCredentials{}
	repo := NewLocalRepository("", credentials)
	service := NewService(repo, credentials, nil, nil)
	initial := State{
		Profiles:        []Profile{{ID: "previous", Name: "personal", Email: "first@example.com"}},
		ActiveProfileID: "previous",
		ConsoleProfiles: []ConsoleProfile{{ID: "console", URL: "https://console.example.com"}},
		ActiveConsoleID: "console",
	}
	if err := repo.Save(ctx, initial); err != nil {
		t.Fatal(err)
	}
	cli := config.Config{Email: "work@example.com", Token: "work-secret", Endpoint: "app.plural.sh"}
	if err := cli.Flush(); err != nil {
		t.Fatal(err)
	}
	id := stableID("app", "default", cli.Email, cli.Endpoint)
	state, err := repo.Load(ctx)
	if err != nil || len(state.Profiles) != 2 || state.ActiveProfileID != "previous" || credentials.values[id] != cli.Token {
		t.Fatalf("new CLI profile was not added alongside the previous selection: %+v, %v", state, err)
	}
	if err := service.ActivateProfile(ctx, id); err != nil {
		t.Fatal(err)
	}
	active, err := service.ActiveApp(ctx)
	if err != nil || active.Email != cli.Email || active.Token != cli.Token {
		t.Fatalf("new CLI login could not be activated: %v", err)
	}
	state, err = repo.Load(ctx)
	if err != nil || len(state.Profiles) != 2 || state.ActiveProfileID != id || state.ActiveConsoleID != initial.ActiveConsoleID {
		t.Fatalf("refresh altered profile selection or added duplicates: %+v, %v", state, err)
	}
	contents, err := os.ReadFile(filepath.Join(repo.Dir, accessRegistryName))
	if err != nil || containsSecret(string(contents), cli.Token) {
		t.Fatal("expected a readable, credential-free profile registry")
	}
}

func TestLateCLILoginPreservesDeviceLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cli := config.Config{Email: "dev@example.com", Token: "cli-secret", Endpoint: "app.plural.sh"}
	id := stableID("app", "default", cli.Email, cli.Endpoint)
	credentials := &memoryCredentials{values: map[string]string{id: "device-secret"}}
	repo := NewLocalRepository("", credentials)
	profile := Profile{ID: id, Name: "default", Email: cli.Email, Endpoint: cli.Endpoint, ManagedByAccess: true}
	if err := repo.Save(t.Context(), State{Profiles: []Profile{profile}, ActiveProfileID: id}); err != nil {
		t.Fatal(err)
	}
	if err := cli.Flush(); err != nil {
		t.Fatal(err)
	}
	state, err := repo.Load(t.Context())
	if err != nil || len(state.Profiles) != 1 || !state.Profiles[0].ManagedByAccess || credentials.values[id] != "device-secret" {
		t.Fatalf("CLI profile replaced the device login: %v", err)
	}
}

func TestLocalAccessRepositoryImportsLegacyConsoleIntoExistingRegistry(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".plural")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, accessRegistryName), []byte("profiles: []\nconsoleProfiles: []\nactiveConsole: https://stale.example/gql\n"), 0600); err != nil {
		t.Fatal(err)
	}
	legacy := "apiVersion: platform.plural.sh/v1alpha1\nkind: Console\nspec:\n  url: https://console.example.com/gql\n  token: console-secret\n"
	if err := os.WriteFile(filepath.Join(dir, "console.yml"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	credentials := &memoryCredentials{}
	repository := NewLocalRepository(home, credentials)
	state, err := repository.Load(t.Context())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(state.ConsoleProfiles) != 1 || state.ActiveConsoleID == "" || state.ActiveConsoleID == "https://stale.example/gql" {
		t.Fatalf("state = %#v", state)
	}
	if credentials.values[state.ActiveConsoleID] != "console-secret" {
		t.Fatalf("stored credential = %q", credentials.values[state.ActiveConsoleID])
	}
}

func containsSecret(value, secret string) bool {
	for i := 0; i+len(secret) <= len(value); i++ {
		if value[i:i+len(secret)] == secret {
			return true
		}
	}
	return false
}
