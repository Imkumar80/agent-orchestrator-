package config

import (
	"strings"
	"testing"
)

func TestSecurityAndLimitSettings(t *testing.T) {
	token := strings.Repeat("k", 32)
	for _, test := range []struct {
		name   string
		values map[string]string
		ok     bool
	}{
		{"defaults", nil, true},
		{"IPv6 loopback", map[string]string{EnvHTTPAddress: "[::1]:8080"}, true},
		{"all interfaces", map[string]string{EnvHTTPAddress: "0.0.0.0:8080"}, false},
		{"no host", map[string]string{EnvHTTPAddress: ":8080"}, false},
		{"private address", map[string]string{EnvHTTPAddress: "192.168.1.2:8080"}, false},
		{"all interfaces with a token", map[string]string{EnvHTTPAddress: "0.0.0.0:8080", EnvAPIToken: token}, true},
		{"short token", map[string]string{EnvAPIToken: "short"}, false},
		{"no tasks", map[string]string{EnvMaxActiveTasks: "0"}, false},
		{"tiny messages", map[string]string{EnvMaxMessageBytes: "1000"}, false},
		{"huge messages", map[string]string{EnvMaxMessageBytes: "999999999"}, false},
		{"large messages", map[string]string{EnvMaxMessageBytes: "67108864"}, true},
	} {
		_, err := LoadFromLookup(func(key string) (string, bool) { value, ok := test.values[key]; return value, ok })
		if test.ok != (err == nil) {
			t.Errorf("%s: %v", test.name, err)
		}
		if err != nil && strings.Contains(err.Error(), token) {
			t.Errorf("%s: the error shows the token", test.name)
		}
	}
}
