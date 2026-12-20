package cd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	// TempCredentialType is the jwt type console mints temporary (just in time) kubernetes credentials as
	TempCredentialType = "jit"
	// TempContextSuffix names the kubeconfig context of a temporary credential, next to the cluster's normal one
	TempContextSuffix = "-temp"
)

// TempCredential is what the CLI reads from a temporary credential's jwt.  The signature isn't checked here, KAS does
// that, this only catches using a credential on the wrong cluster or after it expired before writing a kubeconfig.
type TempCredential struct {
	Token     string
	Type      string    `json:"typ"`
	ClusterID string    `json:"plrl.cluster"`
	RequestID string    `json:"plrl.jit"`
	Groups    []string  `json:"groups"`
	Exp       int64     `json:"exp"`
	ExpiresAt time.Time `json:"-"`
}

// ReadTempToken reads a temporary credential's jwt from a flag's value: "-" reads stdin, so it needn't land in shell
// history or the process list.
func ReadTempToken(value string, stdin io.Reader) (string, error) {
	if value != "-" {
		return strings.TrimSpace(value), nil
	}

	data, err := io.ReadAll(io.LimitReader(stdin, 64*1024))
	if err != nil {
		return "", fmt.Errorf("could not read the temporary credential from stdin: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// ReadTempTokenFile reads a temporary credential's jwt from a file
func ReadTempTokenFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("could not read the temporary credential from %s: %w", path, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// ParseTempCredential decodes a temporary credential's claims, and checks it's one for clusterID which hasn't expired.
func ParseTempCredential(token, clusterID string, now time.Time) (*TempCredential, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("the temporary credential isn't a jwt")
	}

	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, fmt.Errorf("could not decode the temporary credential: %w", err)
	}

	cred := &TempCredential{Token: token}
	if err := json.Unmarshal(payload, cred); err != nil {
		return nil, fmt.Errorf("could not decode the temporary credential: %w", err)
	}

	if cred.Type != TempCredentialType {
		return nil, fmt.Errorf("this isn't a temporary credential, fetch one from the console's temporary credentials page")
	}
	if !strings.EqualFold(cred.ClusterID, clusterID) {
		return nil, fmt.Errorf("this temporary credential was issued for another cluster (%s)", cred.ClusterID)
	}

	cred.ExpiresAt = time.Unix(cred.Exp, 0)
	if cred.Exp == 0 || !now.Before(cred.ExpiresAt) {
		return nil, fmt.Errorf("this temporary credential has expired")
	}
	return cred, nil
}
