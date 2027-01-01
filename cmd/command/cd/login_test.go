package cd

import (
	"errors"
	"flag"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"

	"github.com/pluralsh/plural-cli/pkg/console"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCdLogin(t *testing.T) {
	const (
		ok     = `{"data":{"me":{"id":"1","email":"user@example.invalid","name":"user"}}}`
		denied = `{"data":{"me":null},"errors":[{"message":"unauthenticated"}]}`
	)
	for _, tt := range []struct {
		name, url, flag, pasted, response string
		promptErr                         error
		prompted, checked                 bool
		want                              string
	}{
		{name: "pasted token", url: "console.invalid", pasted: "pasted", response: ok, prompted: true, checked: true, want: "pasted"},
		{name: "pasted token with a full url", url: "https://console.invalid/", pasted: "pasted", response: ok, prompted: true, checked: true, want: "pasted"},
		{name: "refused token", url: "console.invalid", pasted: "wrong", response: denied, prompted: true, checked: true},
		{name: "no token", url: "console.invalid", promptErr: errors.New("no token"), prompted: true},
		{name: "token flag", url: "console.invalid", flag: "flag", want: "flag"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			transport, prompt, url := http.DefaultTransport, promptToken, consoleURL
			t.Cleanup(func() { http.DefaultTransport, promptToken, consoleURL = transport, prompt, url })
			consoleURL = ""

			prompted, checked := false, false
			promptToken = func(_, tokensUrl string) (string, error) {
				prompted = true
				require.Equal(t, "https://console.invalid/profile/access-tokens", tokensUrl)
				return tt.pasted, tt.promptErr
			}
			http.DefaultTransport = roundTripper(func(req *http.Request) (*http.Response, error) {
				checked = true
				require.Equal(t, "console.invalid", req.URL.Host)
				require.Contains(t, req.Header.Get("Authorization"), tt.pasted)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tt.response))}, nil
			})

			flags := flag.NewFlagSet("login", flag.ContinueOnError)
			flags.String("url", tt.url, "")
			flags.String("token", tt.flag, "")
			err := (&Plural{}).HandleCdLogin(cli.NewContext(cli.NewApp(), flags, nil))

			require.Equal(t, tt.want == "", err != nil, "%v", err)
			require.Equal(t, tt.prompted, prompted)
			require.Equal(t, tt.checked, checked)
			require.Equal(t, tt.want, console.ReadConfig().Token)
		})
	}
}
