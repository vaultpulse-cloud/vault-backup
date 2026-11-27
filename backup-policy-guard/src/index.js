const fs = require("node:fs");
const path = require("node:path");
const { scan } = require("./scanner");

function writeOutput(name, value) {
  const outputFile = process.env.GITHUB_OUTPUT;
  if (outputFile) fs.appendFileSync(outputFile, `${name}=${value}\n`);
}

function markdownCell(value) {
  return String(value)
    .replaceAll("|", "\\|")
    .replaceAll("`", "&#96;")
    .replaceAll(/\r?\n/g, " ");
}

function createSummary({ filesScanned, findings }) {
  const lines = [
    "## Vault Backup Backup Policy Guard",
    "",
    `Scanned **${filesScanned}** Terraform and CloudFormation file(s); found **${findings.length}** backup policy issue(s).`,
    "",
  ];

  if (findings.length === 0) {
    lines.push("No missing or disabled backup controls were found in the supported resources.");
    lines.push("");
    lines.push("> This is a static configuration check; it does not confirm deployed state, backup job success, or restoreability.");
    return `${lines.join("\n")}\n`;
  }

  lines.push("| Severity | File | Line | Resource | Finding |");
  lines.push("| --- | --- | ---: | --- | --- |");
  for (const finding of findings) {
    lines.push(
      `| ${markdownCell(finding.severity)} | \`${markdownCell(finding.file)}\` | ${finding.line} | \`${markdownCell(finding.resource)}\` | ${markdownCell(finding.message)} |`,
    );
  }
  lines.push("");
  lines.push("> This is a static configuration check; it does not confirm deployed state, backup job success, or restoreability.");
  return `${lines.join("\n")}\n`;
}

function main() {
  const scanPath = process.env.INPUT_SCAN_PATH || ".";
  const failOn = (process.env.INPUT_FAIL_ON || "warning").toLowerCase();
  if (!["warning", "error", "never"].includes(failOn)) {
    throw new Error(`Invalid fail-on value "${failOn}". Use warning, error, or never.`);
  }

  const result = scan(scanPath);
  const summary = createSummary(result);
  if (process.env.GITHUB_STEP_SUMMARY) {
    fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, summary);
  } else {
    process.stdout.write(summary);
  }

  writeOutput("finding-count", result.findings.length);
  writeOutput("files-scanned", result.filesScanned);

  const shouldFail = result.findings.some((finding) => {
    if (failOn === "never") return false;
    if (failOn === "warning") return finding.severity === "warning" || finding.severity === "error";
    return finding.severity === "error";
  });
  if (shouldFail) process.exitCode = 1;
}

try {
  main();
} catch (error) {
  const message = `Backup Policy Guard failed: ${error.message}`;
  if (process.env.GITHUB_STEP_SUMMARY) {
    fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, `## Vault Backup Backup Policy Guard\n\n${message}\n`);
  }
  process.stderr.write(`${message}\n`);
  process.exitCode = 1;
}
