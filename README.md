# Vault Backup

Self-hosted GitHub repository backup to storage you control.

Vault Backup connects to GitHub through your own GitHub App, backs up selected repositories to Amazon S3 or Azure Blob Storage, and provides a web dashboard for backups, restores, and recovery-readiness reports. It includes local accounts, MFA, teams, and role-based access without subscription or repository limits.

> **Early release:** Test backup and restore on non-critical data before relying on this application. No container image has been published yet; build from source. Run only one application replica.

## Features

- Scheduled and on-demand repository backups, including Git branches, tags and LFS objects.
- Repository metadata and backup history, storage connection tests and readiness reports.
- Restore to an eligible empty repository, or create a repository in a connected GitHub organization; bulk restores are available.
- Your own S3 bucket or Azure Blob container; GitHub credentials and cloud access credentials remain under your control.
- Local authentication, optional GitHub/Google sign-in, MFA, workspace membership and roles.

**Recovery limitations:** Repository settings, secrets, branch protections, issues and pull requests are not restored. For personal GitHub accounts, create an empty destination repository first and grant the app access. Restored workflow files may execute: review Actions settings. Back up PostgreSQL and encryption keys separately and rehearse recovery regularly. AWS/Azure cloud infrastructure backup integrations are experimental and not covered by this quick start.

## Quick start with Docker Compose

Requirements: Docker with Compose, Git, OpenSSL, and outbound HTTPS access. PostgreSQL data is stored in the `postgres-data` volume. The included database is suitable for evaluation; use managed or separately administered PostgreSQL with backups and TLS for production.

```sh
git clone https://github.com/vaultpulse-cloud/vault-backup.git
cd vault-backup
cp .env.example .env
```

Edit `.env` and set **three independently generated secrets**:

```sh
openssl rand -hex 32       # POSTGRES_PASSWORD (hex avoids URL escaping)
openssl rand -hex 32       # JWT_SECRET
openssl rand -base64 32    # CREDENTIALS_ENCRYPTION_KEY
```

Keep `.env` private and never commit it. The encryption key must remain stable across restarts and restores: keep a protected backup. Changing it without migrating encrypted data can make credentials unreadable; there is no automated key-rotation procedure. Changing `JWT_SECRET` invalidates sessions. Do not copy the secrets from another installation.

Existing databases may retain old billing columns; migrations do not delete them. If migrating an older installation, back up the database and retain its original encryption key. The former publicly known development key is rejected; databases using it need a separate credential migration, which is not provided. Some legacy plaintext values that resemble encrypted data will be rejected rather than silently rewritten; migrate them explicitly before startup.

```sh
docker compose up --build -d
docker compose logs -f app
```

Open [http://localhost:8080](http://localhost:8080). The default Compose port binds only to localhost. Register a user, create a workspace, then configure the GitHub App below. SMTP must be configured before email invitations can be delivered.

To expose the application, configure a reverse proxy with HTTPS, update `FRONTEND_URL` and `BACKEND_URL` to the same externally accessible origin, and restrict network access appropriately. Public registration is enabled: restrict access at your proxy or network if you do not want anyone to register. Do not expose PostgreSQL publicly.

## GitHub App setup

Create your own GitHub App and set these URLs using the public origin (HTTPS is required for public GitHub callbacks):

| Setting | Value |
|---|---|
| Homepage URL | `https://your-host/` |
| Setup URL | `https://your-host/api/v1/github/callback` |
| Webhook URL | `https://your-host/api/v1/webhooks/github` |
| Webhook secret | A random secret, also set as `GITHUB_WEBHOOK_SECRET` |

Subscribe to **Installation** events. Set repository permissions: **Contents: read and write**, **Workflows: read and write**, **Administration: read and write**, and **Metadata: read**. Administration permission is needed to create organization restore repositories and set default branches. Approve permissions on each installation.

Set `GITHUB_APP_ID`, `GITHUB_APP_SLUG`, `GITHUB_APP_PRIVATE_KEY` and `GITHUB_WEBHOOK_SECRET` in `.env`, then run `docker compose up -d`. The key is the full PEM with line breaks represented by literal `\n` in a single-quoted `.env` value. Protect the private key. Connect a GitHub account in the dashboard, configure and test your S3 or Azure Blob destination, select repositories, then perform and verify a backup and restore.

For optional GitHub login, configure `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` with callback `https://your-host/api/v1/auth/github/callback`. Google login uses `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` with callback `https://your-host/api/v1/auth/google/callback`. OAuth login is separate from the backup App installation.

## Helm

The chart requires an external PostgreSQL instance and a pre-created Kubernetes Secret with `DATABASE_URL`, `JWT_SECRET`, `CREDENTIALS_ENCRYPTION_KEY` and, for GitHub backups, the GitHub App variables above. Add optional SMTP and OAuth variables to that secret. Create the secret through your normal secrets-management system; avoid putting secrets in Helm values or Git.

Build and push your own image to a registry accessible by the cluster, then:

```sh
helm install vault-backup ./charts/vault-backup \
  --set image.repository=registry.example.com/vault-backup \
  --set image.tag=your-tag \
  --set existingSecret=vault-backup-secrets \
  --set frontendURL=https://backup.example.com \
  --set backendURL=https://backup.example.com
```

Configure ingress and TLS for your cluster using `ingress.enabled`, `ingress.host`, `ingress.className` and `ingress.tlsSecretName`, or supply your own ingress. The chart intentionally runs one replica with a `Recreate` deployment because migrations and background workers are not yet designed for concurrent replicas. The health endpoint checks HTTP availability, not end-to-end backup readiness.

### Deployment guides

- [Kubernetes with Helm](docs/kubernetes.md)
- [Amazon ECS on Fargate](docs/ecs.md)
- [Terraform deployment to an existing ECS environment](docs/terraform-ecs.md)
- [Project website and GitHub Pages setup](docs/pages.md)

These are early-release guides; the Kubernetes and ECS deployments have not yet been verified against live infrastructure. Test with non-critical repositories and rehearse restores before production use.

## Configuration

### Backup intervals

Owners, admins and maintainers can set the workspace backup interval in
Repositories & backups. Use a positive whole number followed by `d` (days),
`h` (hours) or `m` (minutes): `1d`, `24h` and `1m` are accepted. The default
is `1d`. Each repository can override the workspace interval; leave its
interval blank to inherit the workspace setting.

Changing an interval schedules the next enabled backup from the time of the
change and does not change already queued runs. Workspace changes leave
repository overrides untouched. The scheduler polls every 30 seconds, so
intervals are not exact execution-time guarantees; jobs may wait for a worker.

| Variable | Purpose |
|---|---|
| `DATABASE_URL` | PostgreSQL DSN; use TLS for remote databases. Compose supplies it automatically. |
| `JWT_SECRET` | Unique random secret, at least 32 characters. |
| `CREDENTIALS_ENCRYPTION_KEY` | Unique base64-encoded 32-byte AES key. Back it up securely. |
| `FRONTEND_URL`, `BACKEND_URL` | Public origin used for redirects and callbacks. |
| `GITHUB_APP_ID`, `GITHUB_APP_SLUG`, `GITHUB_APP_PRIVATE_KEY`, `GITHUB_WEBHOOK_SECRET` | GitHub App integration. |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `CONTACT_FROM_EMAIL` | Email delivery, including invitations. |
| `CONTACT_TO_EMAIL` | Recipient for the optional contact API. |
| `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET`, `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | Optional OAuth sign-in. |
| `VAULTPULSE_AWS_PRINCIPAL_ARN` | Optional backend AWS principal for S3 cross-account role guidance; otherwise discovered from its credentials. |
| `PORT`, `PUBLIC_DIR` | HTTP port and directory containing the frontend static export. Set by the image. |

S3 and Azure credentials are configured per GitHub connection in the dashboard. Storage and cloud request charges remain your responsibility. Limit IAM/storage permissions, enable secure transport and consider immutable or offline copies. The database, GitHub App key, JWT secret, and encryption key are all sensitive.

## Development and testing

The application uses Go, PostgreSQL, Next.js and Git/LFS. See [CONTRIBUTING.md](CONTRIBUTING.md) for development and pull request guidance. `docker compose up --build` runs the integrated build. For backend tests:

```sh
go test ./...
# Optional integration suite, using a disposable PostgreSQL database:
VAULTPULSE_TEST_DATABASE_URL='postgres://user:password@localhost:5432/testdb?sslmode=disable' go test -p 1 ./...
```

Integration tests run migrations against the supplied database; never use production. For the frontend: `cd frontend && npm ci && npm run lint && NEXT_PUBLIC_API_URL=/api/v1 npm run build`. The CI workflow tests against PostgreSQL, checks the frontend and Backup Policy Guard, lints the chart and builds a container image; GHCR publishing occurs only after this repository is pushed and the workflow runs.

## Contributing and license

Issues and pull requests are welcome. See the [contributing guide](CONTRIBUTING.md), [code of conduct](CODE_OF_CONDUCT.md) and [maintainers](MAINTAINERS.md). Report vulnerabilities privately as described in the [security policy](SECURITY.md).

Apache License 2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE). Earlier
versions were released under MIT; third-party dependencies retain their own
licenses.
