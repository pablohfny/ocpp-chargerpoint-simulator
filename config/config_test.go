package config

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	token := strings.Repeat("t", MinTokenLength)
	password := strings.Repeat("p", MinPasswordLength)

	tests := []struct {
		name  string
		input Config
		valid bool
	}{
		{"loopback without auth", Config{BindAddr: "127.0.0.1"}, true},
		{"localhost without auth", Config{BindAddr: "localhost"}, true},
		{"ipv6 loopback without auth", Config{BindAddr: "::1"}, true},
		{"all interfaces without auth", Config{BindAddr: "0.0.0.0"}, false},
		{"empty bind without auth", Config{BindAddr: ""}, false},
		{"lan address without auth", Config{BindAddr: "192.168.0.2"}, false},
		{"exposed with basic", Config{BindAddr: "0.0.0.0", SimUser: "u", SimPass: password}, true},
		{"exposed with token", Config{BindAddr: "0.0.0.0", APIToken: token}, true},
		{"short password", Config{BindAddr: "127.0.0.1", SimUser: "u", SimPass: password[1:]}, false},
		{"short token", Config{BindAddr: "127.0.0.1", APIToken: token[1:]}, false},
		{"user without password", Config{BindAddr: "127.0.0.1", SimUser: "u"}, false},
		{"password without user", Config{BindAddr: "127.0.0.1", SimPass: password}, false},
		{"fleet without token", Config{BindAddr: "127.0.0.1", Mode: ModeFleet, SimUser: "u", SimPass: password}, false},
		{"fleet with token", Config{BindAddr: "0.0.0.0", Mode: ModeFleet, APIToken: token}, true},
		{"unknown mode", Config{BindAddr: "127.0.0.1", Mode: "open"}, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.input.Mode == "" {
				test.input.Mode = ModeFull
			}
			test.input.MaxChargers = 1

			err := test.input.Validate()

			if (err == nil) != test.valid {
				t.Errorf("Validate() = %v, expected valid=%v", err, test.valid)
			}
		})
	}
}

func TestFleetModeHasNoImplicitDefaultChargerOrBasicAuth(t *testing.T) {
	input := Config{Mode: ModeFleet, ClientID: "virtual", SimUser: "u"}

	if input.DefaultChargerID() != "" || input.AuthEnabled() {
		t.Error("fleet mode must ignore the implicit client id and basic auth")
	}
	input.ClientIDExplicit = true
	if input.DefaultChargerID() != "virtual" {
		t.Error("an explicit CLIENT_ID creates the default charger")
	}
}
