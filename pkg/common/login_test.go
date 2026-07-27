package common

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/bridge"
	"github.com/pluralsh/plural-cli/pkg/config"
)

type loginFactory struct{ client *loginClient }

func (f loginFactory) New(context.Context, string, string) bridge.AuthClient { return f.client }

type loginClient struct{}

func (*loginClient) DeviceLogin(context.Context) (bridge.DeviceAuthorization, error) {
	return bridge.DeviceAuthorization{LoginURL: "https://example.com/device", DeviceToken: "device"}, nil
}
func (*loginClient) PollLoginToken(context.Context, string) (string, error) {
	return "device-jwt", nil
}
func (*loginClient) CurrentIdentity(context.Context) (string, error) {
	return "dev@example.com", nil
}
func (*loginClient) ImpersonateServiceAccount(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (*loginClient) CreateAccessToken(context.Context) (string, error) {
	return "access-token", nil
}

func TestHandleLoginKeepsLegacyPresentationAndPersistsResult(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PLURAL_LOGIN_AFFIRM_REPORT_ERRORS", "true")

	oldService, oldOpen, oldLoggedIn := newAuthService, openLoginURL, loggedIn
	newAuthService = func() *bridge.AuthService {
		return bridge.NewAuthService(loginFactory{client: &loginClient{}}, time.Millisecond)
	}
	openLoginURL = func(string) error { return nil }
	loggedIn = false
	t.Cleanup(func() {
		newAuthService, openLoginURL, loggedIn = oldService, oldOpen, oldLoggedIn
		config.SetConfig(nil)
	})

	app := cli.NewApp()
	app.Commands = []cli.Command{{
		Name:   "login",
		Action: HandleLogin,
		Flags: []cli.Flag{
			cli.StringFlag{Name: "endpoint"},
			cli.StringFlag{Name: "service-account"},
		},
	}}

	output, err := captureLoginOutput(func() error {
		return app.Run([]string{"plural", "login", "--endpoint", "example.com"})
	})
	if err != nil {
		t.Fatalf("login error = %v", err)
	}
	want := "logging into Plural at https://example.com/device\n\nLogged in as dev@example.com!\n"
	if output != want {
		t.Fatalf("output changed\nwant: %q\n got: %q", want, output)
	}

	stored := config.Import(filepath.Join(home, ".plural", config.ConfigName))
	if stored.Email != "dev@example.com" || stored.Token != "access-token" || stored.Endpoint != "example.com" || !stored.ReportErrors {
		t.Fatalf("stored config = %#v", stored)
	}
}

func captureLoginOutput(run func() error) (string, error) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()

	runErr := run()
	_ = w.Close()
	var output bytes.Buffer
	_, copyErr := io.Copy(&output, r)
	_ = r.Close()
	if runErr != nil {
		return "", runErr
	}
	return output.String(), copyErr
}

type loginTransport func(*http.Request) (*http.Response, error)

func (f loginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFailedProfileLoginCanRetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PLURAL_LOGIN_AFFIRM_CURRENT_USER", "true")
	original := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = original
		config.SetConfig(nil)
		loggedIn = false
	})
	conf := config.Config{Email: "user@example.invalid", Token: "saved", Endpoint: "auth.invalid"}
	require.NoError(t, conf.Flush())
	calls := 0
	http.DefaultTransport = loginTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		body := `{"data":{"me":null}}`
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ctx := cli.NewContext(cli.NewApp(), flag.NewFlagSet("up", flag.ContinueOnError), nil)
	require.Error(t, HandleLogin(ctx))
	require.Error(t, HandleLogin(ctx))
	require.Equal(t, 2, calls)
	require.Equal(t, "saved", config.Read().Token)
}

func TestLoginCredentials(t *testing.T) {
	const service = "service@example.invalid"
	for _, tt := range []struct {
		name, command, account string
		device, persist        bool
		wantToken              string
	}{
		{"existing profile on up", "up", "", false, false, "saved"},
		{"existing profile on login", "login", "", false, false, "saved"},
		{"fresh device login", "up", "", true, true, "created"},
		{"temporary service account", "up", service, false, false, "impersonated"},
		{"persistent service account", "login", service, false, true, "created"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PLURAL_LOGIN_AFFIRM_CURRENT_USER", "true")
			original := http.DefaultTransport
			t.Cleanup(func() {
				http.DefaultTransport = original
				config.SetConfig(nil)
				loggedIn = false
			})

			flags := flag.NewFlagSet(tt.command, flag.ContinueOnError)
			flags.String("service-account", tt.account, "")
			ctx := cli.NewContext(cli.NewApp(), flags, nil)
			ctx.Command.Name = tt.command
			conf := config.Config{Email: "user@example.invalid", Token: "saved", Endpoint: "auth.invalid"}
			require.NoError(t, conf.Flush())

			auth := conf.Token
			if tt.device {
				auth = "device"
			}
			var calls []string
			http.DefaultTransport = loginTransport(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "auth.invalid", req.URL.Host)
				require.Equal(t, "Bearer "+auth, req.Header.Get("Authorization"))
				var op struct{ OperationName string }
				require.NoError(t, json.NewDecoder(req.Body).Decode(&op))
				calls = append(calls, op.OperationName)
				var body string
				switch op.OperationName {
				case "Me":
					body = `{"data":{"me":{"id":"1","email":"user@example.invalid"}}}`
				case "ImpersonateServiceAccount":
					auth = "impersonated"
					body = `{"data":{"impersonateServiceAccount":{"email":"service@example.invalid","jwt":"impersonated"}}}`
				case "CreateAccessToken":
					body = `{"data":{"createToken":{"token":"created"}}}`
				default:
					t.Fatalf("unexpected Platform operation %q", op.OperationName)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})

			if tt.device {
				conf.Token = auth
				require.NoError(t, establishLogin(t.Context(), newAuthService(), &conf, tt.account, true))
			} else {
				require.NoError(t, HandleLogin(ctx))
			}
			want := []string{"Me"}
			if tt.account != "" {
				want = append(want, "ImpersonateServiceAccount")
				require.Equal(t, service, config.Read().Email)
			}
			if tt.persist {
				want = append(want, "CreateAccessToken")
			}
			require.Equal(t, want, calls)
			require.Equal(t, tt.wantToken, config.Read().Token)
			config.SetConfig(nil)
			if tt.persist {
				require.Equal(t, "created", config.Read().Token)
			} else {
				require.Equal(t, "saved", config.Read().Token)
			}
		})
	}
}
