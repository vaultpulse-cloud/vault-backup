# Contributing to Vault Backup

Thank you for helping improve Vault Backup. Before contributing, please read
the [code of conduct](CODE_OF_CONDUCT.md). Report vulnerabilities privately
using the process in [SECURITY.md](SECURITY.md), not a public issue.

## Getting started

- For bugs, open an issue describing the behavior, expected result, relevant
  versions and steps to reproduce. Remove credentials and private data first.
- For substantial changes, open an issue to discuss the approach before
  investing in a pull request.
- Fork the repository, create a branch, and make focused changes. Add or update
  tests for behavior changes and documentation for user-facing changes.
- Open a pull request against `main` describing the change, how it was tested,
  any migration or security considerations, and the related issue if applicable.

Maintainers review changes and may request revisions. Branch protection
normally requires an approval, passing checks and resolved conversations;
administrators can bypass it when necessary. Contributors cannot approve their
own pull requests.

## Development

See the [README](README.md) for setup, GitHub App configuration, deployment
limitations and required secrets. Use test accounts, a disposable database and
non-critical repositories. Never commit credentials, private keys, backups or
customer data.

Requirements include Go (the version in `go.mod`), Node.js, npm, Git, Git LFS,
Docker with Compose, and Helm for chart checks.

Run the relevant checks from the repository root:

```sh
go test ./...

# Optional database integration tests: use a disposable PostgreSQL database.
VAULTPULSE_TEST_DATABASE_URL='postgres://user:password@localhost:5432/testdb?sslmode=disable' go test -p 1 ./...

cd frontend
npm ci
npm run lint
NEXT_PUBLIC_API_URL=/api/v1 npm run build
cd ..

cd backup-policy-guard
npm ci
npm test
npm run build
cd ..

helm lint charts/vault-backup --set existingSecret=example --set image.repository=example/vault-backup --set image.tag=test --set frontendURL=https://example.com --set backendURL=https://example.com
docker build -t vault-backup:local .
```

Integration tests run migrations against the supplied database; never use a
production database. Real backup and restore checks require a configured GitHub
App and storage credentials; use non-critical data.

## Licensing

By submitting a contribution, you agree to license it under the project's
[Apache License 2.0](LICENSE). Only submit work you are authorized to
contribute, and preserve applicable third-party license notices.
