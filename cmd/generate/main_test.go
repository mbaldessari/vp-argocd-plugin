package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadEnv(t *testing.T) {
	t.Setenv("ARGOCD_ENV_PARAM_VALUE_FILES", "values-global.yaml\nvalues-hub.yaml")
	t.Setenv("ARGOCD_APP_NAMESPACE", "openshift-gitops")

	env := loadEnv()

	if env["PARAM_VALUE_FILES"] != "values-global.yaml\nvalues-hub.yaml" {
		t.Errorf("expected PARAM_VALUE_FILES to be mapped, got %q", env["PARAM_VALUE_FILES"])
	}
	if env["ARGOCD_APP_NAMESPACE"] != "openshift-gitops" {
		t.Errorf("expected ARGOCD_APP_NAMESPACE, got %q", env["ARGOCD_APP_NAMESPACE"])
	}
}

func TestBuildValueFileArgs(t *testing.T) {
	td := t.TempDir()
	writeTestFile(t, filepath.Join(td, "values-global.yaml"), "global: {}")
	writeTestFile(t, filepath.Join(td, "values-hub.yaml"), "clusterGroup: {}")

	env := map[string]string{
		"PARAM_VALUE_FILES": "values-global.yaml\nvalues-hub.yaml\nmissing.yaml",
	}

	args, cleanup := buildValueFileArgs(env, td)
	if cleanup != nil {
		defer cleanup()
	}

	// Should have 2 files (missing.yaml skipped), each with -f prefix
	if len(args) != 4 {
		t.Fatalf("expected 4 args (-f file -f file), got %d: %v", len(args), args)
	}
	if args[0] != "-f" || args[2] != "-f" {
		t.Errorf("expected -f flags, got %v", args)
	}
}

func TestBuildSetArgs(t *testing.T) {
	// ArgoCD exposes plugin.env keys with dots as separate entries (e.g. ARGOCD_ENV_global.pattern).
	env := map[string]string{
		"ARGOCD_APP_NAMESPACE":   "my-ns",
		"global.pattern":         "mcg",
		"global.clusterPlatform":   "AWS",
	}

	args := buildSetArgs(env)

	// Should have: --set global.namespace=my-ns --set-string global.pattern=mcg --set-string global.clusterPlatform=AWS
	if len(args) != 6 {
		t.Fatalf("expected 6 args, got %d: %v", len(args), args)
	}
	if args[0] != "--set" || args[1] != "global.namespace=my-ns" {
		t.Errorf("expected --set global.namespace=my-ns, got %s %s", args[0], args[1])
	}
	if args[2] != "--set-string" || args[3] != "global.clusterPlatform=AWS" {
		t.Errorf("expected --set-string global.clusterPlatform=AWS, got %s %s", args[2], args[3])
	}
	if args[4] != "--set-string" || args[5] != "global.pattern=mcg" {
		t.Errorf("expected --set-string global.pattern=mcg, got %s %s", args[4], args[5])
	}
}

func TestResolveSharedValueFilesIntegration(t *testing.T) {
	td := t.TempDir()

	// Create a pattern repo layout
	writeTestFile(t, filepath.Join(td, "values-global.yaml"),
		"global:\n  clusterPlatform: AWS\n  pattern: mcg\n")
	writeTestFile(t, filepath.Join(td, "values-hub.yaml"),
		"clusterGroup:\n  name: hub\n  sharedValueFiles:\n    - '/overrides/values-{{ $.Values.global.clusterPlatform }}.yaml'\n")

	// Create the override file so it gets picked up
	if err := os.MkdirAll(filepath.Join(td, "overrides"), 0755); err != nil {
		t.Fatalf("mkdir overrides: %v", err)
	}
	writeTestFile(t, filepath.Join(td, "overrides", "values-AWS.yaml"),
		"override: true\n")

	env := map[string]string{
		"PARAM_VALUE_FILES":      "values-global.yaml\nvalues-hub.yaml",
		"global.clusterPlatform": "AWS",
		"global.pattern":         "mcg",
	}

	vfArgs, _ := buildValueFileArgs(env, td)

	sharedArgs := resolveSharedValueFiles(env, td, vfArgs)

	if len(sharedArgs) != 2 {
		t.Fatalf("expected 2 shared args (-f file), got %d: %v", len(sharedArgs), sharedArgs)
	}
	if sharedArgs[0] != "-f" {
		t.Errorf("expected -f, got %s", sharedArgs[0])
	}
	expected := filepath.Join(td, "overrides", "values-AWS.yaml")
	if sharedArgs[1] != expected {
		t.Errorf("expected %s, got %s", expected, sharedArgs[1])
	}
}

func TestResolveSharedValueFilesNoShared(t *testing.T) {
	td := t.TempDir()

	writeTestFile(t, filepath.Join(td, "values-global.yaml"),
		"global:\n  pattern: mcg\n")
	writeTestFile(t, filepath.Join(td, "values-hub.yaml"),
		"clusterGroup:\n  name: hub\n")

	env := map[string]string{
		"PARAM_VALUE_FILES": "values-global.yaml\nvalues-hub.yaml",
	}

	vfArgs, _ := buildValueFileArgs(env, td)

	sharedArgs := resolveSharedValueFiles(env, td, vfArgs)

	if len(sharedArgs) != 0 {
		t.Errorf("expected no shared args, got %v", sharedArgs)
	}
}

func TestHelmRepoAlias(t *testing.T) {
	tests := []struct {
		dir  string
		want string
	}{
		{"/tmp/cmp-chart-abc123", "_vp_abc123"},
		{"/tmp/cmp-chart-git-def456", "_vp_git-def456"},
		{"/tmp/other-prefix", "_vp_other-prefix"},
	}
	for _, tt := range tests {
		got := helmRepoAlias(tt.dir)
		if got != tt.want {
			t.Errorf("helmRepoAlias(%q) = %q, want %q", tt.dir, got, tt.want)
		}
	}
}

func TestEnvDefault(t *testing.T) {
	env := map[string]string{"KEY": "val"}

	if got := envDefault(env, "KEY", "fallback"); got != "val" {
		t.Errorf("expected val, got %q", got)
	}
	if got := envDefault(env, "MISSING", "fallback"); got != "fallback" {
		t.Errorf("expected fallback, got %q", got)
	}
}

func TestBuildValueFileArgsInlineValues(t *testing.T) {
	td := t.TempDir()
	env := map[string]string{
		"PARAM_INLINE_VALUES": "foo: bar\nbaz: 1",
	}

	args, cleanup := buildValueFileArgs(env, td)
	if cleanup == nil {
		t.Fatal("expected cleanup func for inline values")
	}
	defer cleanup()

	if len(args) != 2 {
		t.Fatalf("expected 2 args (-f tmpfile), got %d: %v", len(args), args)
	}
	if args[0] != "-f" {
		t.Errorf("expected -f, got %s", args[0])
	}

	content, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatalf("read inline file: %v", err)
	}
	if string(content) != "foo: bar\nbaz: 1" {
		t.Errorf("unexpected inline content: %q", content)
	}
}

func TestBuildValueFileArgsEmpty(t *testing.T) {
	td := t.TempDir()
	env := map[string]string{}

	args, cleanup := buildValueFileArgs(env, td)
	if cleanup != nil {
		t.Error("expected nil cleanup for empty env")
	}
	if len(args) != 0 {
		t.Errorf("expected no args, got %v", args)
	}
}

func TestBuildValueFileArgsWhitespaceAndLeadingSlash(t *testing.T) {
	td := t.TempDir()
	writeTestFile(t, filepath.Join(td, "a.yaml"), "a: 1")

	env := map[string]string{
		"PARAM_VALUE_FILES": "  /a.yaml  \n\n  ",
	}

	args, _ := buildValueFileArgs(env, td)
	if len(args) != 2 {
		t.Fatalf("expected 2 args, got %d: %v", len(args), args)
	}
	expected := filepath.Join(td, "a.yaml")
	if args[1] != expected {
		t.Errorf("expected %s, got %s", expected, args[1])
	}
}

func TestHelmSetFromEnvDotKeys(t *testing.T) {
	env := map[string]string{
		"global.pattern":       "mcg",
		"global.clusterPlatform": "AWS",
		"PLAIN_KEY":             "ignored",
	}
	got := helmSetFromEnv(env)

	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d: %v", len(got), got)
	}
	if got["global.pattern"] != "mcg" {
		t.Errorf("expected global.pattern=mcg, got %q", got["global.pattern"])
	}
	if got["global.clusterPlatform"] != "AWS" {
		t.Errorf("expected global.clusterPlatform=AWS, got %q", got["global.clusterPlatform"])
	}
}

func TestResolveChartPathLocal(t *testing.T) {
	env := map[string]string{}
	path, cleanup := resolveChartPath(env)
	if cleanup != nil {
		t.Error("expected nil cleanup for local chart")
	}
	wd, _ := os.Getwd()
	if path != wd {
		t.Errorf("expected cwd %q, got %q", wd, path)
	}
}

func TestCheckArgsGenerate(t *testing.T) {
	origArgs := os.Args
	defer func() { os.Args = origArgs }()

	os.Args = []string{"vp-argocd-plugin", "generate"}
	if got := checkArgs(); got != "generate" {
		t.Errorf("checkArgs() = %q, want %q", got, "generate")
	}
}

func TestCheckArgsInit(t *testing.T) {
	origArgs := os.Args
	defer func() { os.Args = origArgs }()

	os.Args = []string{"vp-argocd-plugin", "init"}
	if got := checkArgs(); got != "init" {
		t.Errorf("checkArgs() = %q, want %q", got, "init")
	}
}

func TestRunInitHealthCheckAndChartMarker(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "https://")
	t.Setenv("VP_CMP_ARGOCD_SERVER", addr)

	t.Cleanup(func() { _ = os.Remove(initChartPathFile) })

	err := runInit()
	if err != nil {
		t.Fatalf("expected success with healthy ArgoCD server, got: %v", err)
	}

	// Verify marker file was written
	path, ok := readInitChartPath()
	if !ok {
		t.Fatal("expected init to write chart path marker")
	}
	wd, _ := os.Getwd()
	if path != wd {
		t.Errorf("expected marker to contain cwd %q, got %q", wd, path)
	}
}

func TestWriteReadInitChartPath(t *testing.T) {
	origDir, _ := os.Getwd()
	tmpDir := t.TempDir()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origDir) }()

	if err := writeInitChartPath("/tmp/test-chart"); err != nil {
		t.Fatalf("writeInitChartPath: %v", err)
	}

	path, ok := readInitChartPath()
	if !ok {
		t.Fatal("expected to read init chart path")
	}
	if path != "/tmp/test-chart" {
		t.Errorf("expected /tmp/test-chart, got %q", path)
	}
}

func TestReadInitChartPathMissing(t *testing.T) {
	origDir, _ := os.Getwd()
	tmpDir := t.TempDir()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origDir) }()

	_, ok := readInitChartPath()
	if ok {
		t.Error("expected false when marker file doesn't exist")
	}
}

func TestWaitForArgoCDHealthyOK(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "https://")
	t.Setenv("VP_CMP_ARGOCD_SERVER", addr)

	if err := waitForArgoCDHealthy(); err != nil {
		t.Errorf("expected success, got: %v", err)
	}
}

func TestWaitForArgoCDHealthyUnreachable(t *testing.T) {
	// Use a listener that immediately closes to get fast connection refused
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	t.Setenv("VP_CMP_ARGOCD_SERVER", addr)

	origMaxRetries := initMaxRetries
	origRetryInterval := initRetryInterval
	defer func() {
		initMaxRetries = origMaxRetries
		initRetryInterval = origRetryInterval
	}()
	initMaxRetries = 2
	initRetryInterval = 100 * time.Millisecond

	if err := waitForArgoCDHealthy(); err == nil {
		t.Fatal("expected error when ArgoCD is unreachable")
	}
}

func TestArgoCDHealthURLAutoDiscover(t *testing.T) {
	t.Setenv("VP_CMP_ARGOCD_SERVER", "")
	t.Setenv("VP_GITOPS_SERVER_SERVICE_HOST", "172.30.206.25")
	t.Setenv("VP_GITOPS_SERVER_SERVICE_PORT_HTTPS", "443")

	got := argoCDHealthURL()
	if got != "https://172.30.206.25:443/healthz" {
		t.Errorf("argoCDHealthURL() = %q, want auto-discovered URL", got)
	}
}

func TestArgoCDHealthURLSkipsRepoServer(t *testing.T) {
	t.Setenv("VP_CMP_ARGOCD_SERVER", "")
	t.Setenv("VP_GITOPS_REPO_SERVER_SERVICE_HOST", "172.30.115.12")
	t.Setenv("VP_GITOPS_REPO_SERVER_SERVICE_PORT", "8081")

	got := argoCDHealthURL()
	expected := "https://openshift-gitops-server.openshift-gitops.svc:443/healthz"
	if got != expected {
		t.Errorf("argoCDHealthURL() = %q, want fallback %q (should skip repo-server)", got, expected)
	}
}

func TestArgoCDHealthURLCustomServer(t *testing.T) {
	t.Setenv("VP_CMP_ARGOCD_SERVER", "my-argocd:443")

	got := argoCDHealthURL()
	if got != "https://my-argocd:443/healthz" {
		t.Errorf("argoCDHealthURL() = %q, want custom server URL", got)
	}
}

func TestWaitForDefaultAppProjectNoCredentials(t *testing.T) {
	// Without in-cluster credentials the check is skipped (returns nil)
	err := waitForDefaultAppProject()
	if err != nil {
		t.Errorf("expected nil when no SA token, got: %v", err)
	}
}

func TestWaitForDefaultAppProjectOK(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/appprojects/default") {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "https://")
	host, port, _ := strings.Cut(addr, ":")

	// Create fake SA credentials
	saDir := t.TempDir()
	writeTestFile(t, filepath.Join(saDir, "token"), "fake-token")
	writeTestFile(t, filepath.Join(saDir, "namespace"), "test-ns")

	origToken, origNS, origCA := saTokenPath, saNamespacePath, saCACertPath
	defer func() { saTokenPath, saNamespacePath, saCACertPath = origToken, origNS, origCA }()
	saTokenPath = filepath.Join(saDir, "token")
	saNamespacePath = filepath.Join(saDir, "namespace")
	saCACertPath = filepath.Join(saDir, "nonexistent-ca") // force InsecureSkipVerify for test TLS server

	t.Setenv("KUBERNETES_SERVICE_HOST", host)
	t.Setenv("KUBERNETES_SERVICE_PORT", port)

	err := waitForDefaultAppProject()
	if err != nil {
		t.Errorf("expected success, got: %v", err)
	}
}

func TestWaitForDefaultAppProjectNotFound(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "https://")
	host, port, _ := strings.Cut(addr, ":")

	saDir := t.TempDir()
	writeTestFile(t, filepath.Join(saDir, "token"), "fake-token")
	writeTestFile(t, filepath.Join(saDir, "namespace"), "test-ns")

	origToken, origNS, origCA := saTokenPath, saNamespacePath, saCACertPath
	origMaxRetries, origRetryInterval := initMaxRetries, initRetryInterval
	defer func() {
		saTokenPath, saNamespacePath, saCACertPath = origToken, origNS, origCA
		initMaxRetries = origMaxRetries
		initRetryInterval = origRetryInterval
	}()
	saTokenPath = filepath.Join(saDir, "token")
	saNamespacePath = filepath.Join(saDir, "namespace")
	saCACertPath = filepath.Join(saDir, "nonexistent-ca")
	initMaxRetries = 2
	initRetryInterval = 100 * time.Millisecond

	t.Setenv("KUBERNETES_SERVICE_HOST", host)
	t.Setenv("KUBERNETES_SERVICE_PORT", port)

	err := waitForDefaultAppProject()
	if err == nil {
		t.Fatal("expected error when AppProject not found")
	}
}

func TestResolveSharedValueFilesNonStringEntry(t *testing.T) {
	td := t.TempDir()

	writeTestFile(t, filepath.Join(td, "values.yaml"),
		"clusterGroup:\n  sharedValueFiles:\n    - 42\n")

	env := map[string]string{}
	vfArgs := []string{"-f", filepath.Join(td, "values.yaml")}

	sharedArgs := resolveSharedValueFiles(env, td, vfArgs)
	if len(sharedArgs) != 0 {
		t.Errorf("expected no shared args for non-string entry, got %v", sharedArgs)
	}
}

func TestResolveSharedValueFilesMissingResolved(t *testing.T) {
	td := t.TempDir()

	writeTestFile(t, filepath.Join(td, "values.yaml"),
		"clusterGroup:\n  sharedValueFiles:\n    - '/nonexistent/file.yaml'\n")

	env := map[string]string{}
	vfArgs := []string{"-f", filepath.Join(td, "values.yaml")}

	sharedArgs := resolveSharedValueFiles(env, td, vfArgs)
	if len(sharedArgs) != 0 {
		t.Errorf("expected no shared args for missing file, got %v", sharedArgs)
	}
}

func TestExtractHost(t *testing.T) {
	tests := []struct {
		url  string
		want string
	}{
		{"https://github.com/org/repo.git", "github.com"},
		{"https://gitlab.example.com:8443/org/repo.git", "gitlab.example.com"},
		{"http://github.com/org/repo", "github.com"},
		{"git@github.com:org/repo.git", "github.com"},
		{"git@gitlab.example.com:org/repo.git", "gitlab.example.com"},
		{"", ""},
	}
	for _, tt := range tests {
		got := extractHost(tt.url)
		if got != tt.want {
			t.Errorf("extractHost(%q) = %q, want %q", tt.url, got, tt.want)
		}
	}
}

func TestConfigureGitAuthNoCreds(t *testing.T) {
	credDir := filepath.Join(t.TempDir(), "nonexistent")
	env := map[string]string{"PARAM_GIT_CREDENTIALS_PATH": credDir}

	gitEnv, cleanup := configureGitAuth(env, "https://github.com/org/repo")
	if gitEnv != nil {
		t.Errorf("expected nil gitEnv, got %v", gitEnv)
	}
	if cleanup != nil {
		t.Error("expected nil cleanup")
	}
}

func TestConfigureGitAuthPassword(t *testing.T) {
	credDir := t.TempDir()
	writeTestFile(t, filepath.Join(credDir, "username"), "myuser")
	writeTestFile(t, filepath.Join(credDir, "password"), "mytoken")

	env := map[string]string{"PARAM_GIT_CREDENTIALS_PATH": credDir}
	gitEnv, cleanup := configureGitAuth(env, "https://github.com/org/repo")
	if cleanup != nil {
		defer cleanup()
	}

	if len(gitEnv) != 1 {
		t.Fatalf("expected 1 env var, got %d: %v", len(gitEnv), gitEnv)
	}
	if !strings.HasPrefix(gitEnv[0], "NETRC=") {
		t.Fatalf("expected NETRC= env var, got %s", gitEnv[0])
	}

	netrcPath := strings.TrimPrefix(gitEnv[0], "NETRC=")
	content, err := os.ReadFile(netrcPath)
	if err != nil {
		t.Fatalf("read netrc: %v", err)
	}
	expected := "machine github.com login myuser password mytoken\n"
	if string(content) != expected {
		t.Errorf("netrc content = %q, want %q", content, expected)
	}
}

func TestConfigureGitAuthSSH(t *testing.T) {
	credDir := t.TempDir()
	writeTestFile(t, filepath.Join(credDir, "sshPrivateKey"), "-----BEGIN OPENSSH PRIVATE KEY-----\nfake\n-----END OPENSSH PRIVATE KEY-----\n")

	env := map[string]string{"PARAM_GIT_CREDENTIALS_PATH": credDir}
	gitEnv, cleanup := configureGitAuth(env, "git@github.com:org/repo.git")
	if cleanup != nil {
		defer cleanup()
	}

	if len(gitEnv) != 1 {
		t.Fatalf("expected 1 env var, got %d: %v", len(gitEnv), gitEnv)
	}
	if !strings.HasPrefix(gitEnv[0], "GIT_SSH_COMMAND=") {
		t.Fatalf("expected GIT_SSH_COMMAND= env var, got %s", gitEnv[0])
	}

	sshCmd := strings.TrimPrefix(gitEnv[0], "GIT_SSH_COMMAND=")
	if !strings.Contains(sshCmd, "-i ") {
		t.Errorf("SSH command should contain -i flag: %s", sshCmd)
	}
	if !strings.Contains(sshCmd, "StrictHostKeyChecking=no") {
		t.Errorf("SSH command should disable host key checking: %s", sshCmd)
	}
}

func TestConfigureGitAuthSSHOverridesPassword(t *testing.T) {
	credDir := t.TempDir()
	writeTestFile(t, filepath.Join(credDir, "sshPrivateKey"), "fake-key")
	writeTestFile(t, filepath.Join(credDir, "username"), "myuser")
	writeTestFile(t, filepath.Join(credDir, "password"), "mytoken")

	env := map[string]string{"PARAM_GIT_CREDENTIALS_PATH": credDir}
	gitEnv, cleanup := configureGitAuth(env, "git@github.com:org/repo.git")
	if cleanup != nil {
		defer cleanup()
	}

	if len(gitEnv) != 1 || !strings.HasPrefix(gitEnv[0], "GIT_SSH_COMMAND=") {
		t.Errorf("SSH should take precedence over password, got %v", gitEnv)
	}
}

func TestConfigureGitAuthEmptyCredDir(t *testing.T) {
	credDir := t.TempDir()
	env := map[string]string{"PARAM_GIT_CREDENTIALS_PATH": credDir}

	gitEnv, cleanup := configureGitAuth(env, "https://github.com/org/repo")
	if gitEnv != nil {
		t.Errorf("expected nil gitEnv for empty cred dir, got %v", gitEnv)
	}
	if cleanup != nil {
		t.Error("expected nil cleanup for empty cred dir")
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
