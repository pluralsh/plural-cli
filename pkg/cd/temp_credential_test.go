package cd

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func tempToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + enc.EncodeToString(payload) + ".sig"
}

func TestParseTempCredential(t *testing.T) {
	now := time.Now()
	cluster := "4b2c0e1e-8f3a-4a7e-9d61-0d7c1c1f2a3b"
	valid := map[string]any{"typ": "jit", "plrl.cluster": cluster, "plrl.jit": "req", "groups": []string{"plrl:jit:admin"}, "exp": now.Add(time.Hour).Unix()}

	with := func(k string, v any) map[string]any {
		c := map[string]any{}
		for key, val := range valid {
			c[key] = val
		}
		c[k] = v
		return c
	}

	tests := []struct {
		name    string
		token   string
		cluster string
		err     string
	}{
		{name: "valid", token: tempToken(t, valid), cluster: cluster},
		{name: "cluster id in another case", token: tempToken(t, valid), cluster: strings.ToUpper(cluster)},
		{name: "another cluster", token: tempToken(t, valid), cluster: "other", err: "another cluster"},
		{name: "a normal jwt", token: tempToken(t, with("typ", "access")), cluster: cluster, err: "isn't a temporary credential"},
		{name: "expired", token: tempToken(t, with("exp", now.Add(-time.Minute).Unix())), cluster: cluster, err: "expired"},
		{name: "not a jwt", token: "plrl-token", cluster: cluster, err: "isn't a jwt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cred, err := ParseTempCredential(tt.token, tt.cluster, now)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("expected error containing %q, got %v", tt.err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cred.RequestID != "req" || len(cred.Groups) != 1 {
				t.Fatalf("unexpected claims: %+v", cred)
			}
		})
	}
}

func TestReadTempToken(t *testing.T) {
	tok, err := ReadTempToken("-", strings.NewReader("  a.b.c\n"))
	if err != nil || tok != "a.b.c" {
		t.Fatalf("got %q, %v", tok, err)
	}

	tok, err = ReadTempToken(" a.b.c ", nil)
	if err != nil || tok != "a.b.c" {
		t.Fatalf("got %q, %v", tok, err)
	}
}
