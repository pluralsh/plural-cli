package common

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/config"
)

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
		pasted, created        bool
		wantToken              string
	}{
		{"existing profile on up", "up", "", false, false, "saved"},
		{"existing profile on login", "login", "", false, false, "saved"},
		{"pasted access token", "up", "", true, false, "pasted"},
		{"pasted access token and temporary service account", "up", service, true, false, "impersonated"},
		{"pasted access token and persistent service account", "login", service, true, true, "created"},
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
			saved := conf.Token
			if tt.pasted {
				saved = "pasted"
				flags.String("endpoint", conf.Endpoint, "")
				t.Setenv("PLURAL_LOGIN_AFFIRM_REPORT_ERRORS", "false")
				stubPrompt(t, "pasted", nil)
			} else {
				require.NoError(t, conf.Flush())
			}
			auth := saved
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

			require.NoError(t, HandleLogin(ctx))
			want := []string{"Me"}
			if tt.account != "" {
				want = append(want, "ImpersonateServiceAccount")
				require.Equal(t, service, config.Read().Email)
			}
			if tt.created {
				want = append(want, "CreateAccessToken")
			}
			require.Equal(t, want, calls)
			require.Equal(t, tt.wantToken, config.Read().Token)
			config.SetConfig(nil)
			if tt.created {
				require.Equal(t, "created", config.Read().Token)
			} else {
				require.Equal(t, saved, config.Read().Token)
			}
		})
	}
}

func stubPrompt(t *testing.T, token string, err error) {
	t.Helper()
	read := readToken
	t.Cleanup(func() { readToken = read })
	readToken = func(string) (string, error) { return token, err }
}

func TestLoginWithoutATokenSavesNothing(t *testing.T) {
	for name, err := range map[string]error{"blank": nil, "not a terminal": errors.New("inappropriate ioctl for device")} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			stubPrompt(t, "", err)
			flags := flag.NewFlagSet("login", flag.ContinueOnError)
			flags.String("endpoint", "auth.invalid", "")
			require.Error(t, HandleLogin(cli.NewContext(cli.NewApp(), flags, nil)))
			require.False(t, config.Exists())
		})
	}
}
