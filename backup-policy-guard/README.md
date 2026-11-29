# Vault Backup Backup Policy Guard

Vault Backup Backup Policy Guard is a GitHub Action that statically checks AWS infrastructure-as-code for a small set of missing backup controls. It requires no AWS credentials and does not contact your cloud accounts.

## Supported checks

| Resource | Terraform | CloudFormation |
| --- | --- | --- |
| RDS DB instances | `aws_db_instance.backup_retention_period` must be at least 1 day | `AWS::RDS::DBInstance.Properties.BackupRetentionPeriod` must be at least 1 day |
| RDS clusters | `aws_rds_cluster.backup_retention_period` must be at least 1 day | `AWS::RDS::DBCluster.Properties.BackupRetentionPeriod` must be at least 1 day |
| DynamoDB tables | `point_in_time_recovery { enabled = true }` | `PointInTimeRecoverySpecification.PointInTimeRecoveryEnabled: true` |

Dynamic Terraform expressions and CloudFormation intrinsic values are reported for review instead of being assumed compliant. The action currently checks configuration only: it does not confirm deployed state, backup job success, recovery-point age, or whether a restore works.

## Usage

```yaml
name: Backup policy

on:
  pull_request:
    paths:
      - "**/*.tf"
      - "**/*.yaml"
      - "**/*.yml"
      - "**/*.json"

permissions:
  contents: read

jobs:
  backup-policy:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: OWNER/REPOSITORY/backup-policy-guard@TAG
        with:
          scan-path: .
          fail-on: warning
```

Replace the `uses:` value with the repository and release tag where this Action is published. The action scans Terraform files and YAML/JSON files containing supported CloudFormation resource types. It skips common generated/dependency directories, including `.terraform`, `node_modules`, `vendor`, and `dist`.

### Inputs

| Input | Default | Description |
| --- | --- | --- |
| `scan-path` | `.` | Repository directory to scan |
| `fail-on` | `warning` | `warning` fails on all findings, `error` fails only on scanner errors, and `never` always exits successfully |

The action writes a findings table to the GitHub Actions job summary and exposes `finding-count` and `files-scanned` outputs.

## Development

```sh
npm ci
npm test
npm run build
```

`dist/index.js` is the bundled runtime entry point used by the action. Commit it
with `dist/licenses.txt`, which contains notices for bundled dependencies.
