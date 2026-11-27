package config

import (
	"strings"
	"testing"
)

func TestValidateRequiresExplicitSecrets(t *testing.T) {
	valid := Config{DatabaseURL: "postgres://example", JWTSecret: strings.Repeat("x", 32), CredentialsEncryptionKey: "a-valid-key"}
	for _, test := range []struct {
		name string
		edit func(*Config)
	}{
		{"database", func(c *Config) { c.DatabaseURL = "" }},
		{"short JWT", func(c *Config) { c.JWTSecret = "short" }},
		{"old JWT", func(c *Config) { c.JWTSecret = "development-secret-key-change-in-production-12345" }},
		{"missing key", func(c *Config) { c.CredentialsEncryptionKey = "" }},
		{"old key", func(c *Config) { c.CredentialsEncryptionKey = "nZISoUCR06COqupbSKIqmg0Q/szDpXINKHXAfxm5tW4=" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := valid
			test.edit(&cfg)
			if cfg.Validate() == nil {
				t.Fatal("expected invalid configuration to be rejected")
			}
		})
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
}
