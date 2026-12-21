package provider

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fatih/color"
)

func TestAWSPreflightOutput(t *testing.T) {
	for _, decision := range []string{"allowed", "explicitDeny"} {
		t.Run(decision, func(t *testing.T) {
			var checks atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/xml")
				switch r.FormValue("Action") {
				case "GetCallerIdentity":
					fmt.Fprint(w, `<GetCallerIdentityResponse><GetCallerIdentityResult>
						<Arn>arn:aws:iam::123456789012:user/test</Arn>
					</GetCallerIdentityResult></GetCallerIdentityResponse>`)
				case "SimulatePrincipalPolicy":
					checks.Add(1)
					fmt.Fprintf(w, `<SimulatePrincipalPolicyResponse><SimulatePrincipalPolicyResult>
						<EvaluationResults><member><EvalActionName>eks:CreateCluster</EvalActionName>
						<EvalDecision>%s</EvalDecision></member></EvaluationResults>
					</SimulatePrincipalPolicyResult></SimulatePrincipalPolicyResponse>`, decision)
				default:
					t.Errorf("unexpected AWS action %q", r.FormValue("Action"))
					http.Error(w, "unexpected action", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			t.Setenv("AWS_ACCESS_KEY_ID", "test")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
			t.Setenv("AWS_REGION", "us-east-2")
			t.Setenv("AWS_ENDPOINT_URL_STS", server.URL)
			t.Setenv("AWS_ENDPOINT_URL_IAM", server.URL)
			t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")

			var output bytes.Buffer
			stdout, stderr := color.Output, color.Error
			color.Output, color.Error = &output, &output
			defer func() { color.Output, color.Error = stdout, stderr }()

			ctx := t.Context()
			err := (awsSetup{}).Preflights(ctx, map[string]string{"region": "us-east-2", "cluster": "test"})
			if checks.Load() != 1 {
				t.Fatalf("expected one IAM simulation, got %d (err=%v)", checks.Load(), err)
			}
			if decision == "allowed" && err != nil {
				t.Fatal(err)
			}
			if decision == "explicitDeny" && (err == nil || !strings.Contains(err.Error(), "eks:CreateCluster")) {
				t.Fatalf("missing permission not returned to wizard: %v", err)
			}
			if output.Len() != 0 {
				t.Errorf("wizard wrote to the terminal: %q", output.String())
			}

			output.Reset()
			cli := &AWSProvider{goContext: &ctx}
			cliErr := cli.Preflights()[0].Validate()
			if (cliErr == nil) != (err == nil) || !strings.Contains(output.String(), "Test IAM Permissions") {
				t.Fatalf("CLI result: %v, output: %q", cliErr, output.String())
			}
			want := "✓"
			if decision == "explicitDeny" {
				want = "Required permission eks:CreateCluster"
			}
			if !strings.Contains(output.String(), want) {
				t.Fatalf("CLI missing %q in %q", want, output.String())
			}
		})
	}
}
