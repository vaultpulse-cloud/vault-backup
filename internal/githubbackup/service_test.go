package githubbackup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidBucketName(t *testing.T) {
	tests := []struct {
		name  string
		valid bool
	}{
		{name: "vaultpulse-backups-123", valid: true},
		{name: "customer.backups", valid: true},
		{name: "ab", valid: false},
		{name: "UPPERCASE", valid: false},
		{name: "bad..bucket", valid: false},
		{name: "192.168.1.1", valid: false},
		{name: "-invalid", valid: false},
		{name: "invalid-", valid: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := validBucketName(test.name); got != test.valid {
				t.Errorf("validBucketName(%q) = %t, want %t", test.name, got, test.valid)
			}
		})
	}
}

func TestValidRepositoryName(t *testing.T) {
	tests := []struct {
		name  string
		valid bool
	}{
		{name: "octo-org/project", valid: true},
		{name: "octo-org/sub_project.v2", valid: true},
		{name: "octo-org", valid: false},
		{name: "octo-org/../private", valid: false},
		{name: "octo-org/repo?token=leak", valid: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := validRepositoryName(test.name); got != test.valid {
				t.Errorf("validRepositoryName(%q) = %t, want %t", test.name, got, test.valid)
			}
		})
	}
}

func TestExtractArchive(t *testing.T) {
	tempDir := t.TempDir()
	archivePath := filepath.Join(tempDir, "backup.tar.gz")
	writeTestArchive(t, archivePath, "repository.git/HEAD", "ref: refs/heads/main\n")
	destination := filepath.Join(tempDir, "restore")
	if err := os.Mkdir(destination, 0700); err != nil {
		t.Fatalf("create extraction directory: %v", err)
	}
	if err := extractArchive(context.Background(), archivePath, destination); err != nil {
		t.Fatalf("extractArchive returned error: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(destination, "repository.git", "HEAD"))
	if err != nil {
		t.Fatalf("read extracted file: %v", err)
	}
	if string(got) != "ref: refs/heads/main\n" {
		t.Fatalf("extracted contents = %q", got)
	}
}

func TestExtractArchiveRejectsPathTraversal(t *testing.T) {
	tempDir := t.TempDir()
	archivePath := filepath.Join(tempDir, "malicious.tar.gz")
	writeTestArchive(t, archivePath, "../outside", "must not be written")
	destination := filepath.Join(tempDir, "restore")
	if err := os.Mkdir(destination, 0700); err != nil {
		t.Fatalf("create extraction directory: %v", err)
	}
	if err := extractArchive(context.Background(), archivePath, destination); err == nil {
		t.Fatal("expected archive path traversal to be rejected")
	}
	if _, err := os.Stat(filepath.Join(tempDir, "outside")); !os.IsNotExist(err) {
		t.Fatalf("path traversal created an outside file, stat error = %v", err)
	}
}

func writeTestArchive(t *testing.T, archivePath, name, contents string) {
	t.Helper()
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create test archive: %v", err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	if err := tarWriter.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     0600,
		Size:     int64(len(contents)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("write test archive header: %v", err)
	}
	if _, err := strings.NewReader(contents).WriteTo(tarWriter); err != nil {
		t.Fatalf("write test archive content: %v", err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatalf("close test tar writer: %v", err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatalf("close test gzip writer: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close test archive: %v", err)
	}
}

func TestPrincipalFromCallerARN(t *testing.T) {
	cases := map[string]string{
		"arn:aws:sts::123456789012:assumed-role/vaultpulse-ecs-task/abc123": "arn:aws:iam::123456789012:role/vaultpulse-ecs-task",
		"arn:aws-us-gov:sts::123456789012:assumed-role/Role/session":        "arn:aws-us-gov:iam::123456789012:role/Role",
		"arn:aws:iam::123456789012:user/kamil":                              "arn:aws:iam::123456789012:user/kamil",
	}
	for input, want := range cases {
		if got := principalFromCallerARN(input); got != want {
			t.Errorf("principalFromCallerARN(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRepositoryHasWorkflows(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		want bool
	}{
		{"no workflows", "README.md", false},
		{"workflow in history", ".github/workflows/build.yml", true},
		{"nested lookalike", "docs/.github/workflows/build.yml", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			run := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
				cmd.Env = append(safeGitEnv(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, output)
				}
			}
			run("init", "-q", "-b", "main")
			file := filepath.Join(dir, tc.path)
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			run("add", ".")
			run("commit", "-qm", "add file")
			run("rm", tc.path)
			run("commit", "-qm", "remove file")
			got, err := repositoryHasWorkflows(t.Context(), dir)
			if err != nil || got != tc.want {
				t.Fatalf("repositoryHasWorkflows = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestRunGitWithTokenReportsRedactedErrors(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf 'remote: refusing workflow push with token %s\\n' \"$GITHUB_BACKUP_TOKEN\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const token = "ghs_test_sensitive_token"
	err := runGitWithToken(t.Context(), dir, filepath.Join(dir, "askpass"), token, "push", "--all", "origin")
	if err == nil || !strings.Contains(err.Error(), "refusing workflow push") || !strings.Contains(err.Error(), "[REDACTED]") || strings.Contains(err.Error(), token) {
		t.Fatalf("expected actionable redacted Git error, got %v", err)
	}
}

func TestGitDiagnosticOutputIsBounded(t *testing.T) {
	var output gitDiagnosticOutput
	p := []byte(strings.Repeat("x", 32*1024))
	if n, err := output.Write(p); n != len(p) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if output.Len() != 16*1024 {
		t.Fatalf("output length = %d", output.Len())
	}
}

func TestRestoreArchivePushesCodeBranchesAndTags(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "0")
	root := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", dir}, args...)...)
		command.Env = append(safeGitEnv(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return string(output)
	}
	source := filepath.Join(root, "source")
	run(root, "init", "-q", "-b", "main", source)
	if err := os.WriteFile(filepath.Join(source, "README.md"), []byte("restore this code\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run(source, "add", ".")
	run(source, "commit", "-qm", "initial")
	run(source, "branch", "feature")
	run(source, "tag", "v1")
	backup := filepath.Join(root, "backup")
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	run(root, "clone", "--mirror", source, filepath.Join(backup, "repository.git"))
	archive := filepath.Join(backup, "backup.tar.gz")
	if err := createArchive(t.Context(), backup, archive); err != nil {
		t.Fatal(err)
	}
	extracted := filepath.Join(root, "extracted")
	if err := os.Mkdir(extracted, 0700); err != nil {
		t.Fatal(err)
	}
	if err := extractArchive(t.Context(), archive, extracted); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target.git")
	run(root, "init", "--bare", "-q", target)
	repo := filepath.Join(extracted, "repository.git")
	config := "[core]\n\tbare = true\n\thooksPath = /dev/null\n[remote \"origin\"]\n\turl = " + target + "\n"
	if err := os.WriteFile(filepath.Join(repo, "config"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--all", "--tags"} {
		if err := runGitWithToken(t.Context(), repo, filepath.Join(root, "askpass"), "test-token", "push", flag, "origin"); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := run(target, "show-ref"), run(source, "show-ref"); got != want {
		t.Fatalf("restored refs differ:\ngot %s\nwant %s", got, want)
	}
	if got := run(target, "show", "main:README.md"); got != "restore this code\n" {
		t.Fatalf("restored file = %q", got)
	}
}

func TestRepositoryUsesLFS(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	run := func(dir string, args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", dir}, args...)...)
		command.Env = append(safeGitEnv(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	newRepo := func(files map[string]string, removeAfter ...string) string {
		dir := t.TempDir()
		run(dir, "init", "-q", "-b", "main")
		for name, content := range files {
			full := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run(dir, "add", "-A")
		run(dir, "commit", "-q", "-m", "init")
		for _, name := range removeAfter {
			run(dir, "rm", "-q", name)
			run(dir, "commit", "-q", "-m", "remove")
		}
		return dir
	}
	cases := map[string]struct {
		dir  string
		want bool
	}{
		"no attributes":       {newRepo(map[string]string{"README.md": "hi"}), false},
		"non-LFS attributes":  {newRepo(map[string]string{".gitattributes": "*.sh text eol=lf\n# *.bin filter=lfs\n"}), false},
		"nested LFS":          {newRepo(map[string]string{"assets/.gitattributes": "*.psd filter=lfs diff=lfs merge=lfs -text\n"}), true},
		"LFS only in history": {newRepo(map[string]string{".gitattributes": "*.bin filter=lfs -text\n", "README.md": "hi"}, ".gitattributes"), true},
	}
	for name, tc := range cases {
		got, err := repositoryUsesLFS(context.Background(), tc.dir)
		if err != nil || got != tc.want {
			t.Errorf("%s: repositoryUsesLFS = %v, %v; want %v", name, got, err, tc.want)
		}
	}
}
