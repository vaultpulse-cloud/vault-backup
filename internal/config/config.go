package config

import (
	"fmt"
	"os"
	"strings"
)

type Config struct {
	Port               string
	DatabaseURL        string
	JWTSecret          string
	GoogleClientID     string
	GoogleClientSecret string
	GitHubClientID     string
	GitHubClientSecret string
	FrontendURL        string
	BackendURL         string

	// Contact form email delivery
	SMTPHost         string
	SMTPPort         string
	SMTPUsername     string
	SMTPPassword     string
	ContactFromEmail string
	ContactToEmail   string

	// CredentialsEncryptionKey is a base64-encoded 32-byte AES-256 key used
	// to encrypt cloud account credentials (access keys/secrets) at rest.
	// See internal/secure.
	CredentialsEncryptionKey string

	// OriginVerifySecret, if set, is a shared secret CloudFront attaches as
	// the X-Origin-Verify header on every request it forwards to the
	// backend's API Gateway origin. Since API Gateway HTTP APIs don't
	// support resource policies (unlike REST APIs), this is what stops
	// someone from calling the backend's public execute-api.* URL directly
	// and bypassing CloudFront's WAF/caching entirely. Empty disables the
	// check (e.g. local dev, or the ALB-based deployment where the ALB's
	// own security group already restricted access).
	OriginVerifySecret string

	GitHubAppID         string
	GitHubAppSlug       string
	GitHubAppPrivateKey string
	GitHubWebhookSecret string

	// AWSPrincipalARN is the IAM principal customer S3 roles must trust.
	// Empty means it is discovered from the backend's AWS credentials.
	AWSPrincipalARN string
}

func Load() *Config {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		// Terraform/ECS sets granular DB_* vars rather than a single
		// DATABASE_URL, so build the DSN from those if present.
		dbHost := os.Getenv("DB_HOST")
		if dbHost != "" {
			dbPort := os.Getenv("DB_PORT")
			if dbPort == "" {
				dbPort = "5432"
			}
			dbUser := os.Getenv("DB_USER")
			if dbUser == "" {
				dbUser = "postgres"
			}
			dbName := os.Getenv("DB_NAME")
			if dbName == "" {
				dbName = "cloudbackup_db"
			}
			dbSSLMode := os.Getenv("DB_SSLMODE")
			if dbSSLMode == "" {
				dbSSLMode = "require" // RDS endpoints are reachable over TLS; default to it in production
			}
			databaseURL = fmt.Sprintf(
				"host=%s user=%s password=%s dbname=%s port=%s sslmode=%s",
				dbHost, dbUser, os.Getenv("DB_PASSWORD"), dbName, dbPort, dbSSLMode,
			)
		}
	}

	jwtSecret := os.Getenv("JWT_SECRET")

	frontendURL := os.Getenv("FRONTEND_URL")
	if frontendURL == "" {
		frontendURL = "http://localhost:3000"
	}

	backendURL := os.Getenv("BACKEND_URL")
	if backendURL == "" {
		backendURL = "http://localhost:" + port
	}

	smtpPort := os.Getenv("SMTP_PORT")
	if smtpPort == "" {
		smtpPort = "587"
	}

	contactToEmail := os.Getenv("CONTACT_TO_EMAIL")

	contactFromEmail := os.Getenv("CONTACT_FROM_EMAIL")
	if contactFromEmail == "" {
		contactFromEmail = contactToEmail
	}

	credentialsEncryptionKey := os.Getenv("CREDENTIALS_ENCRYPTION_KEY")

	return &Config{
		Port:               port,
		DatabaseURL:        databaseURL,
		JWTSecret:          jwtSecret,
		GoogleClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		GitHubClientID:     os.Getenv("GITHUB_CLIENT_ID"),
		GitHubClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
		FrontendURL:        frontendURL,
		BackendURL:         backendURL,

		SMTPHost:         os.Getenv("SMTP_HOST"),
		SMTPPort:         smtpPort,
		SMTPUsername:     os.Getenv("SMTP_USERNAME"),
		SMTPPassword:     os.Getenv("SMTP_PASSWORD"),
		ContactFromEmail: contactFromEmail,
		ContactToEmail:   contactToEmail,

		CredentialsEncryptionKey: credentialsEncryptionKey,
		OriginVerifySecret:       os.Getenv("ORIGIN_VERIFY_SECRET"),
		GitHubAppID:              os.Getenv("GITHUB_APP_ID"),
		GitHubAppSlug:            os.Getenv("GITHUB_APP_SLUG"),
		GitHubAppPrivateKey:      os.Getenv("GITHUB_APP_PRIVATE_KEY"),
		GitHubWebhookSecret:      os.Getenv("GITHUB_WEBHOOK_SECRET"),
		AWSPrincipalARN:          os.Getenv("VAULTPULSE_AWS_PRINCIPAL_ARN"),
	}
}

// Validate rejects missing credentials and known development secrets before startup.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.DatabaseURL) == "" {
		return fmt.Errorf("DATABASE_URL or DB_HOST must be set")
	}
	if len(c.JWTSecret) < 32 || c.JWTSecret == "development-secret-key-change-in-production-12345" {
		return fmt.Errorf("JWT_SECRET must be a unique, random secret of at least 32 characters")
	}
	if c.CredentialsEncryptionKey == "" || c.CredentialsEncryptionKey == "nZISoUCR06COqupbSKIqmg0Q/szDpXINKHXAfxm5tW4=" {
		return fmt.Errorf("CREDENTIALS_ENCRYPTION_KEY must be a unique, random base64-encoded 32-byte key")
	}
	return nil
}
