package welcome

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pluralsh/plural-cli/pkg/bridge/access"
	"github.com/pluralsh/plural-cli/pkg/config"
	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/pluralsh/plural-cli/pkg/manifest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestLocalSourceReadsActiveConsoleWithoutMigratingCredentials(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	source := NewLocalSource("dev")
	legacy := &console.Config{Url: "https://legacy.example.com", Token: "legacy-secret"}
	if err := legacy.Save(); err != nil {
		t.Fatal(err)
	}
	if got := source.readConsole(); !got.Configured || got.URL != legacy.Url {
		t.Fatalf("legacy console = %#v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".plural", "access.yml")); !os.IsNotExist(err) {
		t.Fatalf("reading welcome metadata created a registry or stat failed: %v", err)
	}

	repo := access.NewLocalRepository(dir, nil)
	state := access.State{
		ConsoleProfiles: []access.ConsoleProfile{
			{ID: "one", URL: "https://one.example.com"},
			{ID: "two", URL: "https://two.example.com"},
		},
		ActiveConsoleID: "two",
	}
	if err := repo.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if got := source.readConsole(); !got.Configured || got.URL != state.ConsoleProfiles[1].URL {
		t.Fatalf("active console = %#v", got)
	}
	state.ActiveConsoleID = "missing"
	if err := repo.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if got := source.readConsole(); !got.Configured || got.URL != legacy.Url {
		t.Fatalf("fallback console = %#v", got)
	}
}

func TestLocalContextSourceReadsStateWithoutCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	config.SetConfig(nil)
	t.Cleanup(func() { config.SetConfig(nil) })

	appConfig := &config.Config{Email: "dev@example.com", Token: "app-secret"}
	if err := appConfig.Flush(); err != nil {
		t.Fatalf("save app config: %v", err)
	}
	consoleConfig := &console.Config{Url: "https://console.example.com", Token: "console-secret"}
	if err := consoleConfig.Save(); err != nil {
		t.Fatalf("save console config: %v", err)
	}

	root := filepath.Join(t.TempDir(), "workspace")
	nested := filepath.Join(root, "services", "api")
	if err := os.MkdirAll(nested, 0755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	project := &manifest.ProjectManifest{
		Cluster: "platform-prod", Project: "acme", Provider: "aws", Region: "eu-west-1",
		Owner: &manifest.Owner{Email: "deploy@example.com"},
	}
	if err := project.Write(filepath.Join(root, "workspace.yaml")); err != nil {
		t.Fatalf("write workspace: %v", err)
	}
	oldWorkingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	if err := os.Chdir(nested); err != nil {
		t.Fatalf("change working directory: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWorkingDirectory) })

	kubeconfig := filepath.Join(home, "kubeconfig")
	kube := clientcmdapi.NewConfig()
	kube.CurrentContext = "plural-platform-prod"
	if err := clientcmd.WriteToFile(*kube, kubeconfig); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)

	snapshot, err := NewLocalSource("v1").Read(t.Context())
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if snapshot.Version != "v1" || snapshot.App.Email != "dev@example.com" || snapshot.App.Endpoint != "https://app.plural.sh" {
		t.Fatalf("app snapshot = %#v", snapshot.App)
	}
	if snapshot.Console.URL != "https://console.example.com" {
		t.Fatalf("console snapshot = %#v", snapshot.Console)
	}
	if snapshot.Workspace.Name != "platform-prod" || snapshot.Workspace.Owner != "deploy@example.com" {
		t.Fatalf("workspace snapshot = %#v", snapshot.Workspace)
	}
	if snapshot.KubeContext != "plural-platform-prod" {
		t.Fatalf("kube context = %q", snapshot.KubeContext)
	}
}

func TestWelcomeShowsAppAccountSavedByUp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := access.NewLocalRepository("", nil)
	profile := access.Profile{ID: "up", Name: "default", Email: "demo@example.com", Endpoint: "app.example.com", ManagedByAccess: true}
	if err := repo.Save(t.Context(), access.State{Profiles: []access.Profile{profile}, ActiveProfileID: profile.ID}); err != nil {
		t.Fatal(err)
	}
	got := NewLocalSource("dev").readAppProfile()
	if !got.Configured || got.Email != profile.Email || got.Endpoint != "https://app.example.com" {
		t.Fatalf("wrong active account: %+v", got)
	}
}
