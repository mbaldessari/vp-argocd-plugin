//go:build integration

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// requireHelm skips if helm is not installed.
func requireHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not found in PATH, skipping integration test")
	}
}

// buildBinary builds the plugin binary into a temp directory and returns
// its path.
func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "vp-argocd-plugin")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/generate/")
	cmd.Dir = filepath.Join(projectRoot(t))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}
	return bin
}

// projectRoot walks up from the test file to find go.mod.
func projectRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find project root (go.mod)")
		}
		dir = parent
	}
}

// setupPatternRepo creates a realistic pattern repo layout in a temp
// directory. It contains a simple helm chart, values files with
// sharedValueFiles, and override files.
func setupPatternRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()

	// Initialize a git repo so gitRepoRoot() works
	run(t, repo, "git", "init")
	run(t, repo, "git", "config", "user.email", "test@test.com")
	run(t, repo, "git", "config", "user.name", "Test")

	// -- Pattern values files --

	writeFile(t, filepath.Join(repo, "values-global.yaml"), `
global:
  pattern: integration-test
  clusterPlatform: AWS
  clusterVersion: "4.14"
  repoURL: https://github.com/test/repo
  targetRevision: main
`)

	writeFile(t, filepath.Join(repo, "values-hub.yaml"), `
clusterGroup:
  name: hub
  sharedValueFiles:
    - '/overrides/values-{{ $.Values.global.clusterPlatform }}.yaml'
    - '/overrides/values-{{ $.Values.global.clusterVersion }}-{{ $.Values.clusterGroup.name }}.yaml'
`)

	// -- Override files --

	os.MkdirAll(filepath.Join(repo, "overrides"), 0755)

	writeFile(t, filepath.Join(repo, "overrides", "values-AWS.yaml"), `
awsOverride: true
awsRegion: us-east-1
`)

	writeFile(t, filepath.Join(repo, "overrides", "values-4.14-hub.yaml"), `
versionOverride: true
ocpVersion: "4.14"
`)

	// -- Simple helm chart (simulates the clustergroup chart) --

	chartDir := filepath.Join(repo, "chart")
	os.MkdirAll(filepath.Join(chartDir, "templates"), 0755)

	writeFile(t, filepath.Join(chartDir, "Chart.yaml"), `
apiVersion: v2
name: test-chart
version: 0.1.0
`)

	writeFile(t, filepath.Join(chartDir, "values.yaml"), `
global: {}
clusterGroup: {}
awsOverride: false
versionOverride: false
`)

	// Template that renders values so we can verify overrides were applied
	writeFile(t, filepath.Join(chartDir, "templates", "configmap.yaml"), `
apiVersion: v1
kind: ConfigMap
metadata:
  name: test-config
  namespace: {{ .Release.Namespace }}
data:
  pattern: {{ .Values.global.pattern | default "unset" | quote }}
  clusterPlatform: {{ .Values.global.clusterPlatform | default "unset" | quote }}
  awsOverride: {{ .Values.awsOverride | quote }}
  versionOverride: {{ .Values.versionOverride | quote }}
  {{- if .Values.awsRegion }}
  awsRegion: {{ .Values.awsRegion | quote }}
  {{- end }}
  {{- if .Values.ocpVersion }}
  ocpVersion: {{ .Values.ocpVersion | quote }}
  {{- end }}
`)

	// Commit so git rev-parse works
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "init")

	return repo
}

func run(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s failed: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestIntegrationSingleSource tests the full CMP flow with a single-source
// chart (chart lives in the pattern repo).
func TestIntegrationSingleSource(t *testing.T) {
	requireHelm(t)
	bin := buildBinary(t)
	repo := setupPatternRepo(t)

	chartDir := filepath.Join(repo, "chart")

	cmd := exec.Command(bin, "generate")
	cmd.Dir = chartDir // CMP runs from the chart directory
	cmd.Env = append(os.Environ(),
		"ARGOCD_ENV_PARAM_VALUE_FILES=values-global.yaml\nvalues-hub.yaml",
		"ARGOCD_ENV_global.clusterPlatform=AWS",
		"ARGOCD_ENV_global.clusterVersion=4.14",
		"ARGOCD_ENV_clusterGroup.name=hub",
		"ARGOCD_ENV_global.pattern=integration-test",
		"ARGOCD_APP_NAME=test-app",
		"ARGOCD_APP_NAMESPACE=test-ns",
		// Set HOME to tmp so helm doesn't use the real home
		"HOME="+t.TempDir(),
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plugin failed: %v\n%s", err, out)
	}

	output := string(out)

	// Verify the rendered output contains expected values
	assertContains(t, output, "name: test-config", "configmap name")
	assertContains(t, output, "namespace: test-ns", "namespace")
	assertContains(t, output, `pattern: "integration-test"`, "pattern value")
	assertContains(t, output, `clusterPlatform: "AWS"`, "clusterPlatform value")

	// Verify sharedValueFiles overrides were applied
	assertContains(t, output, `awsOverride: "true"`, "AWS override from sharedValueFiles")
	assertContains(t, output, `awsRegion: "us-east-1"`, "AWS region from sharedValueFiles")
	assertContains(t, output, `versionOverride: "true"`, "version override from sharedValueFiles")
	assertContains(t, output, `ocpVersion: "4.14"`, "OCP version from sharedValueFiles")
}

// TestIntegrationNoSharedValueFiles tests that the plugin works correctly
// when no sharedValueFiles are defined.
func TestIntegrationNoSharedValueFiles(t *testing.T) {
	requireHelm(t)
	bin := buildBinary(t)
	repo := t.TempDir()

	// Init git repo
	run(t, repo, "git", "init")
	run(t, repo, "git", "config", "user.email", "test@test.com")
	run(t, repo, "git", "config", "user.name", "Test")

	writeFile(t, filepath.Join(repo, "values-global.yaml"), `
global:
  pattern: no-shared
`)
	writeFile(t, filepath.Join(repo, "values-hub.yaml"), `
clusterGroup:
  name: hub
`)

	// Simple chart
	chartDir := filepath.Join(repo, "chart")
	os.MkdirAll(filepath.Join(chartDir, "templates"), 0755)
	writeFile(t, filepath.Join(chartDir, "Chart.yaml"), `
apiVersion: v2
name: simple-chart
version: 0.1.0
`)
	writeFile(t, filepath.Join(chartDir, "templates", "configmap.yaml"), `
apiVersion: v1
kind: ConfigMap
metadata:
  name: simple
data:
  pattern: {{ .Values.global.pattern | default "unset" | quote }}
`)

	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "init")

	cmd := exec.Command(bin, "generate")
	cmd.Dir = chartDir
	cmd.Env = append(os.Environ(),
		"ARGOCD_ENV_PARAM_VALUE_FILES=values-global.yaml\nvalues-hub.yaml",
		"ARGOCD_ENV_global.pattern=no-shared",
		"ARGOCD_APP_NAME=simple-app",
		"ARGOCD_APP_NAMESPACE=default",
		"HOME="+t.TempDir(),
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plugin failed: %v\n%s", err, out)
	}

	output := string(out)
	assertContains(t, output, "name: simple", "configmap name")
	assertContains(t, output, `pattern: "no-shared"`, "pattern value")
}

// TestIntegrationInlineValues tests that PARAM_INLINE_VALUES are passed
// through to helm template correctly.
func TestIntegrationInlineValues(t *testing.T) {
	requireHelm(t)
	bin := buildBinary(t)
	repo := t.TempDir()

	run(t, repo, "git", "init")
	run(t, repo, "git", "config", "user.email", "test@test.com")
	run(t, repo, "git", "config", "user.name", "Test")

	writeFile(t, filepath.Join(repo, "values-global.yaml"), `
global:
  pattern: inline-test
`)

	chartDir := filepath.Join(repo, "chart")
	os.MkdirAll(filepath.Join(chartDir, "templates"), 0755)
	writeFile(t, filepath.Join(chartDir, "Chart.yaml"), `
apiVersion: v2
name: inline-chart
version: 0.1.0
`)
	writeFile(t, filepath.Join(chartDir, "templates", "configmap.yaml"), `
apiVersion: v1
kind: ConfigMap
metadata:
  name: inline
data:
  extra: {{ .Values.extraParam | default "missing" | quote }}
`)

	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "init")

	cmd := exec.Command(bin, "generate")
	cmd.Dir = chartDir
	cmd.Env = append(os.Environ(),
		"ARGOCD_ENV_PARAM_VALUE_FILES=values-global.yaml",
		"ARGOCD_ENV_PARAM_INLINE_VALUES=extraParam: from-inline",
		"ARGOCD_APP_NAME=inline-app",
		"ARGOCD_APP_NAMESPACE=default",
		"HOME="+t.TempDir(),
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plugin failed: %v\n%s", err, out)
	}

	output := string(out)
	assertContains(t, output, `extra: "from-inline"`, "inline value")
}

// TestIntegrationMultipleSharedValueFiles tests resolution of multiple
// sharedValueFiles entries, including when some resolve to non-existent
// files (should be silently skipped).
func TestIntegrationMultipleSharedValueFiles(t *testing.T) {
	requireHelm(t)
	bin := buildBinary(t)
	repo := setupPatternRepo(t)

	// The setupPatternRepo creates two sharedValueFiles entries:
	//   /overrides/values-AWS.yaml (exists)
	//   /overrides/values-4.14-hub.yaml (exists)
	// Let's also add a third that won't resolve to an existing file
	writeFile(t, filepath.Join(repo, "values-hub.yaml"), `
clusterGroup:
  name: hub
  sharedValueFiles:
    - '/overrides/values-{{ $.Values.global.clusterPlatform }}.yaml'
    - '/overrides/values-{{ $.Values.global.clusterVersion }}-{{ $.Values.clusterGroup.name }}.yaml'
    - '/overrides/values-{{ $.Values.global.clusterPlatform }}-nonexistent.yaml'
`)
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "add third shared value file")

	chartDir := filepath.Join(repo, "chart")

	cmd := exec.Command(bin, "generate")
	cmd.Dir = chartDir
	cmd.Env = append(os.Environ(),
		"ARGOCD_ENV_PARAM_VALUE_FILES=values-global.yaml\nvalues-hub.yaml",
		"ARGOCD_ENV_global.clusterPlatform=AWS",
		"ARGOCD_ENV_global.clusterVersion=4.14",
		"ARGOCD_ENV_clusterGroup.name=hub",
		"ARGOCD_ENV_global.pattern=integration-test",
		"ARGOCD_APP_NAME=test-app",
		"ARGOCD_APP_NAMESPACE=test-ns",
		"HOME="+t.TempDir(),
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plugin failed: %v\n%s", err, out)
	}

	output := string(out)

	// Both existing overrides should be applied
	assertContains(t, output, `awsOverride: "true"`, "AWS override applied")
	assertContains(t, output, `versionOverride: "true"`, "version override applied")

	// The nonexistent override should have been silently skipped (no error)
}

func assertContains(t *testing.T, output, substr, description string) {
	t.Helper()
	if !strings.Contains(output, substr) {
		t.Errorf("%s: expected output to contain %q, got:\n%s", description, substr, output)
	}
}
