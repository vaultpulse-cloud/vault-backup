# Security Policy

## Supported versions

Vault Backup is early-stage and has no supported release series yet. Security
fixes are developed for the latest code on `main`; older commits and
installations may not receive fixes. Operators should follow project updates
and test upgrades before deployment.

## Reporting a vulnerability

Please do not report suspected vulnerabilities in public issues, discussions
or pull requests. Use GitHub's private vulnerability reporting:

1. Open the [security advisory page](https://github.com/vaultpulse-cloud/vault-backup/security/advisories).
2. Select **Report a vulnerability** and submit a private report.
3. Include the affected version or commit, impact, reproduction steps and any
   suggested mitigation. Do not include real credentials, backups or private
   customer data.

If GitHub's reporting form is unavailable, contact
[support@vaultpulse.cloud](mailto:support@vaultpulse.cloud) and avoid sending
secrets. Maintainers will review the report, coordinate a fix and disclosure
with the reporter where appropriate, and share updates through the private
report. Response and fix times depend on maintainer availability.

## Deployment

Use the security precautions and recovery limitations in the
[README](README.md), including network access restrictions, secure credential
handling and separate backups of PostgreSQL and encryption keys. Test restores
using non-critical data before relying on the application.
