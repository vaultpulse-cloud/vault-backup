const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { scan, parseTerraform, parseCloudFormation } = require("../src/scanner");

test("Terraform RDS retention passes for positive numeric values", () => {
  const findings = parseTerraform(`
resource "aws_db_instance" "primary" {
  backup_retention_period = 7
}
`, "main.tf");
  assert.equal(findings.length, 0);
});

test("Terraform RDS retention flags missing, disabled, and dynamic values", () => {
  const findings = parseTerraform(`
resource "aws_db_instance" "missing" {}
resource "aws_rds_cluster" "disabled" {
  backup_retention_period = 0
}
resource "aws_db_instance" "dynamic" {
  backup_retention_period = var.retention_days
}
`, "main.tf");
  assert.equal(findings.length, 3);
  assert.match(findings[0].message, /not explicitly configured/);
  assert.match(findings[1].message, /set to 0 days/);
  assert.match(findings[2].message, /cannot be evaluated statically/);
});

test("Terraform DynamoDB checks point-in-time recovery", () => {
  const findings = parseTerraform(`
resource "aws_dynamodb_table" "enabled" {
  point_in_time_recovery {
    enabled = true
  }
}
resource "aws_dynamodb_table" "disabled" {
  point_in_time_recovery {
    enabled = false
  }
}
resource "aws_dynamodb_table" "missing" {}
`, "main.tf");
  assert.equal(findings.length, 2);
  assert.match(findings[0].message, /not enabled/);
  assert.match(findings[1].message, /not enabled/);
});

test("CloudFormation checks RDS and DynamoDB controls", () => {
  const findings = parseCloudFormation(`
Resources:
  Db:
    Type: AWS::RDS::DBInstance
    Properties:
      BackupRetentionPeriod: 0
  Table:
    Type: AWS::DynamoDB::Table
    Properties:
      PointInTimeRecoverySpecification:
        PointInTimeRecoveryEnabled: false
`, "template.yaml");
  assert.equal(findings.length, 2);
  assert.match(findings[0].message, /is 0/);
  assert.match(findings[1].message, /is false/);
});

test("CloudFormation resolves intrinsic-tagged values as dynamic", () => {
  const findings = parseCloudFormation(`
Resources:
  Db:
    Type: AWS::RDS::DBInstance
    Properties:
      BackupRetentionPeriod: !Ref RetentionDays
`, "template.yaml");
  assert.equal(findings.length, 1);
  assert.match(findings[0].message, /dynamic/);
});

test("CloudFormation supports JSON templates", () => {
  const findings = parseCloudFormation(JSON.stringify({
    Resources: {
      Db: {
        Type: "AWS::RDS::DBInstance",
        Properties: { BackupRetentionPeriod: 7 },
      },
      Table: {
        Type: "AWS::DynamoDB::Table",
        Properties: {
          PointInTimeRecoverySpecification: {
            PointInTimeRecoveryEnabled: true,
          },
        },
      },
    },
  }), "template.json");
  assert.equal(findings.length, 0);
});

test("CloudFormation reports malformed supported templates", () => {
  const findings = parseCloudFormation(`
Resources:
  Db:
    Type: AWS::RDS::DBInstance
    Properties: [
`, "broken.yaml");
  assert.equal(findings.length, 1);
  assert.match(findings[0].message, /Could not parse template/);
});

test("repository scan excludes ignored directories and counts supported files", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "backup-policy-guard-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));

  fs.writeFileSync(path.join(root, "main.tf"), `
resource "aws_db_instance" "primary" {
  backup_retention_period = 0
}
`);
  fs.mkdirSync(path.join(root, ".terraform"), { recursive: true });
  fs.writeFileSync(path.join(root, ".terraform", "generated.tf"), `
resource "aws_db_instance" "ignored" {}
`);

  const result = scan(root);
  assert.equal(result.filesScanned, 1);
  assert.equal(result.findings.length, 1);
  assert.equal(result.findings[0].file, "main.tf");
});
