package console_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pluralsh/plural-cli/pkg/console"
)

func TestConfigValidate(t *testing.T) {
	for url, valid := range map[string]bool{
		"https://console.test.onplural.sh/gql": true,
		"http://127.0.0.1:38211/gql":           true,
		"http://localhost:8080/gql":            true,
		"http://[::1]:8080/gql":                true,
		"http://console.test.onplural.sh/gql":  false,
		"http://10.0.0.5:8080/gql":             false,
		"http://localhost.evil.example.com":    false,
	} {
		err := (&console.Config{Url: url}).Validate()
		if valid {
			assert.NoError(t, err, url)
		} else {
			assert.Error(t, err, url)
		}
	}
}
