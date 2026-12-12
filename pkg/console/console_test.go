package console_test

import (
	"testing"

	"github.com/pluralsh/plural-cli/pkg/console"
	"github.com/stretchr/testify/assert"
)

func TestNormalizeUrl(t *testing.T) {
	tests := []struct {
		name                string
		url, expectedResult string
		expectError         bool
	}{

		{
			name:           `valid url should stay the same`,
			url:            "https://console.test.onplural.sh/gql",
			expectedResult: "https://console.test.onplural.sh/gql",
		},
		{
			name:           `trailing slash should be removed`,
			url:            "https://console.test.onplural.sh/gql/",
			expectedResult: "https://console.test.onplural.sh/gql",
		},
		{
			name:           `protocol should be set to https`,
			url:            "http://console.test.onplural.sh/gql",
			expectedResult: "https://console.test.onplural.sh/gql",
		},
		{
			name:           `protocol should be set to https`,
			url:            "console.test.onplural.sh/gql",
			expectedResult: "https://console.test.onplural.sh/gql",
		},
		{
			name:           `/gql path should be added`,
			url:            "https://console.test.onplural.sh",
			expectedResult: "https://console.test.onplural.sh/gql",
		},
		{
			name:           `loopback consoles are plain http, they're proxies on the same host`,
			url:            "http://127.0.0.1:38211/gql",
			expectedResult: "http://127.0.0.1:38211/gql",
		},
		{
			name:           `localhost is loopback`,
			url:            "http://localhost:8080",
			expectedResult: "http://localhost:8080/gql",
		},
		{
			name:           `an ipv6 loopback is too`,
			url:            "http://[::1]:8080/gql",
			expectedResult: "http://[::1]:8080/gql",
		},
		{
			name:           `loopback over https stays https`,
			url:            "https://127.0.0.1:8080/gql",
			expectedResult: "https://127.0.0.1:8080/gql",
		},
		{
			name:           `only loopback hosts may use http`,
			url:            "http://10.0.0.5:8080/gql",
			expectedResult: "https://10.0.0.5:8080/gql",
		},
		{
			name:           `a host merely named like loopback is not`,
			url:            "http://localhost.evil.example.com/gql",
			expectedResult: "https://localhost.evil.example.com/gql",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expectedResult, console.NormalizeUrl(test.url))
		})
	}
}

func TestNormalizeExtUrl(t *testing.T) {
	tests := []struct {
		name                string
		url, expectedResult string
		expectError         bool
	}{
		{
			name:           `valid url should stay the same`,
			url:            "https://console.test.onplural.sh/ext/gql",
			expectedResult: "https://console.test.onplural.sh/ext/gql",
		},
		{
			name:           `trailing slash should be removed`,
			url:            "https://console.test.onplural.sh/ext/gql/",
			expectedResult: "https://console.test.onplural.sh/ext/gql",
		},
		{
			name:           `protocol should be set to https`,
			url:            "http://console.test.onplural.sh/ext/gql",
			expectedResult: "https://console.test.onplural.sh/ext/gql",
		},
		{
			name:           `protocol should be set to https`,
			url:            "console.test.onplural.sh/ext/gql",
			expectedResult: "https://console.test.onplural.sh/ext/gql",
		},
		{
			name:           `/gql/ext path should be added`,
			url:            "https://console.test.onplural.sh",
			expectedResult: "https://console.test.onplural.sh/ext/gql",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expectedResult, console.NormalizeExtUrl(test.url))
		})
	}
}
