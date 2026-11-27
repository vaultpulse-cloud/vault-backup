const fs = require("node:fs");
const path = require("node:path");
const YAML = require("yaml");

const IGNORED_DIRECTORIES = new Set([
  ".git",
  ".terraform",
  "node_modules",
  "vendor",
  "dist",
  "build",
]);

const CFN_TYPES = new Set([
  "AWS::RDS::DBInstance",
  "AWS::RDS::DBCluster",
  "AWS::DynamoDB::Table",
]);

function lineAt(source, offset) {
  return source.slice(0, offset).split("\n").length;
}

function matchingBrace(source, openIndex) {
  let depth = 0;
  let quote = null;
  let escaped = false;
  let lineComment = false;
  let blockComment = false;

  for (let index = openIndex; index < source.length; index += 1) {
    const char = source[index];
    const next = source[index + 1];

    if (lineComment) {
      if (char === "\n") lineComment = false;
      continue;
    }
    if (blockComment) {
      if (char === "*" && next === "/") {
        blockComment = false;
        index += 1;
      }
      continue;
    }
    if (quote) {
      if (escaped) {
        escaped = false;
      } else if (char === "\\") {
        escaped = true;
      } else if (char === quote) {
        quote = null;
      }
      continue;
    }

    if (char === "#" || (char === "/" && next === "/")) {
      lineComment = true;
      if (char === "/") index += 1;
      continue;
    }
    if (char === "/" && next === "*") {
      blockComment = true;
      index += 1;
      continue;
    }
    if (char === '"' || char === "'") {
      quote = char;
      continue;
    }
    if (char === "{") depth += 1;
    if (char === "}") {
      depth -= 1;
      if (depth === 0) return index;
    }
  }

  return -1;
}

function parseTerraform(source, file) {
  const findings = [];
  const resourcePattern =
    /resource\s+"(aws_db_instance|aws_rds_cluster|aws_dynamodb_table|aws_dynamodb_table_point_in_time_recovery)"\s+"([^"]+)"\s*\{/g;
  let match;

  while ((match = resourcePattern.exec(source)) !== null) {
    const [resourceType, resourceName] = [match[1], match[2]];
    const openIndex = match.index + match[0].lastIndexOf("{");
    const closeIndex = matchingBrace(source, openIndex);
    if (closeIndex === -1) {
      findings.push({
        file,
        line: lineAt(source, match.index),
        severity: "error",
        resource: `${resourceType}.${resourceName}`,
        message: "Could not parse this Terraform resource block; review its backup settings manually.",
      });
      continue;
    }

    const body = source.slice(openIndex + 1, closeIndex);
    const resourceLabel = `${resourceType}.${resourceName}`;
    if (resourceType === "aws_db_instance" || resourceType === "aws_rds_cluster") {
      const retention = body.match(/^\s*backup_retention_period\s*=\s*([^\s#]+)/m);
      if (!retention) {
        findings.push({
          file,
          line: lineAt(source, match.index),
          severity: "warning",
          resource: resourceLabel,
          message: "Backup retention is not explicitly configured. Set backup_retention_period to a value of at least 1 day.",
        });
        continue;
      }

      const value = retention[1].replaceAll(/["']/g, "");
      const retentionLine = lineAt(source, openIndex + 1 + retention.index);
      if (/^\d+$/.test(value) && Number(value) < 1) {
        findings.push({
          file,
          line: retentionLine,
          severity: "warning",
          resource: resourceLabel,
          message: "Backup retention is set to 0 days; configure at least 1 day to enable automated backups.",
        });
      } else if (!/^\d+$/.test(value)) {
        findings.push({
          file,
          line: retentionLine,
          severity: "warning",
          resource: resourceLabel,
          message: `Backup retention uses "${value}", which cannot be evaluated statically. Confirm it resolves to at least 1 day.`,
        });
      }
      continue;
    }

    const pitrResource = resourceType === "aws_dynamodb_table_point_in_time_recovery";
    const pitrBlock = body.match(/point_in_time_recovery\s*\{([^}]*)\}/s);
    const enabled = pitrResource
      ? body.match(/^\s*enabled\s*=\s*(true|false|[^\s#]+)/m)
      : pitrBlock?.[1].match(/^\s*enabled\s*=\s*(true|false|[^\s#]+)/m);

    if (!enabled || enabled[1] === "false") {
      findings.push({
        file,
        line: lineAt(source, match.index),
        severity: "warning",
        resource: resourceLabel,
        message: "Point-in-time recovery is not enabled. Set point_in_time_recovery { enabled = true }.",
      });
    } else if (enabled[1] !== "true") {
      findings.push({
        file,
        line: lineAt(source, openIndex + 1 + (pitrBlock?.index ?? 0)),
        severity: "warning",
        resource: resourceLabel,
        message: `Point-in-time recovery uses "${enabled[1]}", which cannot be evaluated statically. Confirm it resolves to true.`,
      });
    }
  }

  return findings;
}

function resourceLine(source, logicalId, resource) {
  const typeOffset = source.indexOf(`Type: ${resource.Type}`);
  const jsonTypeOffset = source.indexOf(`"Type":"${resource.Type}"`);
  const offset = typeOffset >= 0 ? typeOffset : jsonTypeOffset;
  if (offset >= 0) return lineAt(source, offset);

  const logicalIdOffset = source.indexOf(logicalId);
  return logicalIdOffset >= 0 ? lineAt(source, logicalIdOffset) : 1;
}

function checkCloudFormationResource(source, file, logicalId, resource) {
  if (!resource || !CFN_TYPES.has(resource.Type)) return [];
  const properties = resource.Properties || {};
  const line = resourceLine(source, logicalId, resource);
  const label = `${resource.Type} (${logicalId})`;

  if (resource.Type === "AWS::RDS::DBInstance" || resource.Type === "AWS::RDS::DBCluster") {
    const retention = properties.BackupRetentionPeriod;
    if (retention === undefined || retention === null) {
      return [{
        file,
        line,
        severity: "warning",
        resource: label,
        message: "BackupRetentionPeriod is not explicitly configured. Set it to at least 1 day.",
      }];
    }
    if (typeof retention === "number" && retention < 1) {
      return [{
        file,
        line,
        severity: "warning",
        resource: label,
        message: "BackupRetentionPeriod is 0; configure at least 1 day to enable automated backups.",
      }];
    }
    if (typeof retention !== "number") {
      return [{
        file,
        line,
        severity: "warning",
        resource: label,
        message: "BackupRetentionPeriod is dynamic and cannot be evaluated statically. Confirm it resolves to at least 1 day.",
      }];
    }
    return [];
  }

  const pitr = properties.PointInTimeRecoverySpecification?.PointInTimeRecoveryEnabled;
  if (pitr !== true) {
    return [{
      file,
      line,
      severity: "warning",
      resource: label,
      message: pitr === false
        ? "PointInTimeRecoveryEnabled is false; enable point-in-time recovery for this table."
        : "PointInTimeRecoverySpecification.PointInTimeRecoveryEnabled is not explicitly true.",
    }];
  }
  return [];
}

function parseCloudFormation(source, file) {
  if (!source.includes("AWS::RDS::DBInstance") &&
      !source.includes("AWS::RDS::DBCluster") &&
      !source.includes("AWS::DynamoDB::Table")) {
    return [];
  }

  let template;
  try {
    template = YAML.parse(source, {
      customTags: [
        { tag: "!Ref", resolve: (value) => value },
        { tag: "!Sub", resolve: (value) => value },
        { tag: "!GetAtt", resolve: (value) => value },
        { tag: "!If", resolve: (value) => value },
        { tag: "!Join", resolve: (value) => value },
        { tag: "!FindInMap", resolve: (value) => value },
        { tag: "!ImportValue", resolve: (value) => value },
        { tag: "!Select", resolve: (value) => value },
        { tag: "!Split", resolve: (value) => value },
        { tag: "!Base64", resolve: (value) => value },
        { tag: "!GetAZs", resolve: (value) => value },
        { tag: "!Condition", resolve: (value) => value },
        { tag: "!Equals", resolve: (value) => value },
        { tag: "!And", resolve: (value) => value },
        { tag: "!Or", resolve: (value) => value },
        { tag: "!Not", resolve: (value) => value },
      ],
    });
  } catch (error) {
    return [{
      file,
      line: 1,
      severity: "error",
      resource: "CloudFormation template",
      message: `Could not parse template: ${error.message}`,
    }];
  }

  const resources = template?.Resources;
  if (!resources || typeof resources !== "object") return [];
  return Object.entries(resources).flatMap(([logicalId, resource]) =>
    checkCloudFormationResource(source, file, logicalId, resource),
  );
}

function discoverFiles(root) {
  const files = [];
  const pending = [root];

  while (pending.length > 0) {
    const current = pending.pop();
    let entries;
    try {
      entries = fs.readdirSync(current, { withFileTypes: true });
    } catch (error) {
      throw new Error(`Cannot read scan path "${current}": ${error.message}`);
    }

    for (const entry of entries) {
      const fullPath = path.join(current, entry.name);
      if (entry.isDirectory()) {
        if (!IGNORED_DIRECTORIES.has(entry.name) && !entry.name.startsWith(".")) pending.push(fullPath);
        continue;
      }
      if (!entry.isFile()) continue;
      if (entry.name.endsWith(".tf")) {
        files.push(fullPath);
      } else if (/\.(yaml|yml|json)$/i.test(entry.name)) {
        const contents = fs.readFileSync(fullPath, "utf8");
        if (contents.includes("AWS::RDS::DBInstance") ||
            contents.includes("AWS::RDS::DBCluster") ||
            contents.includes("AWS::DynamoDB::Table")) {
          files.push(fullPath);
        }
      }
    }
  }

  return files.sort();
}

function scan(root) {
  const absoluteRoot = path.resolve(root);
  const files = discoverFiles(absoluteRoot);
  const findings = [];

  for (const file of files) {
    const source = fs.readFileSync(file, "utf8");
    const relativeFile = path.relative(absoluteRoot, file).split(path.sep).join("/");
    if (file.endsWith(".tf")) {
      findings.push(...parseTerraform(source, relativeFile));
    } else {
      findings.push(...parseCloudFormation(source, relativeFile));
    }
  }

  return { filesScanned: files.length, findings };
}

module.exports = { scan, parseTerraform, parseCloudFormation };
