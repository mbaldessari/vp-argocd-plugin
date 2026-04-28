package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hybrid-cloud-patterns/patterns-operator/pkg/values"
)

const defaultGitCredentialsDir = "/var/run/vp-git-credentials"
const initChartPathFile = ".vp-init-chart-path"

var (
	saTokenPath     = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	saCACertPath    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	saNamespacePath = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

// Set via -ldflags at build time.
var gitCommit = "unknown"

func main() {
	subcmd := checkArgs()

	log.SetPrefix("VP_CMP: ")
	log.SetFlags(0)

	log.Printf("vp-argocd-plugin commit=%s", gitCommit)

	switch subcmd {
	case "init":
		if err := runInit(); err != nil {
			log.Fatalf("Init failed: %v", err)
		}
	case "generate":
		retryConfig := getRetryConfig()
		err := executeWithRetry(func() error {
			return mainWithRetry()
		}, retryConfig, "plugin execution")
		if err != nil {
			log.Fatalf("Plugin execution failed: %v", err)
		}
	}
}

// loadEnv reads all ARGOCD_ENV_* vars and maps them to unprefixed names.
// Also returns regular env vars as fallback.
func loadEnv() map[string]string {
	env := make(map[string]string)
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if after, ok := strings.CutPrefix(k, "ARGOCD_ENV_"); ok {
			env[after] = v
		}
		// Keep the original too for ARGOCD_APP_* vars
		env[k] = v
	}
	return env
}

func gitRepoRoot() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return mustGetwd()
	}
	return strings.TrimSpace(string(out))
}

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		log.Fatalf("getwd: %v", err)
	}
	return wd
}

const defaultArgoCDServerName = "openshift-gitops-server"

var (
	initMaxRetries    = 20
	initRetryInterval = 30 * time.Second
)

// runInit checks that ArgoCD is ready, downloads the chart if needed,
// and builds helm dependencies. The chart path is written to a marker
// file so generate can skip the download.
func runInit() error {
	if err := waitForArgoCDHealthy(); err != nil {
		return err
	}
	if err := waitForDefaultAppProject(); err != nil {
		return err
	}

	env := loadEnv()
	chartPath, _ := resolveChartPath(env)
	helmDepBuild(chartPath)

	if err := writeInitChartPath(chartPath); err != nil {
		return fmt.Errorf("failed to write init chart marker: %v", err)
	}
	log.Printf("Chart prepared at %s", chartPath)

	return nil
}

// waitForDefaultAppProject polls the Kubernetes API for the default
// AppProject. This prevents a race where ArgoCD's /healthz is up but
// the operator hasn't created the default project yet, causing syncs
// to fail with InvalidSpecError.
func waitForDefaultAppProject() error {
	token, err := os.ReadFile(saTokenPath)
	if err != nil {
		log.Printf("No in-cluster credentials available, skipping AppProject check")
		return nil
	}

	ns, err := os.ReadFile(saNamespacePath)
	if err != nil {
		ns = []byte("openshift-gitops")
	}
	namespace := strings.TrimSpace(string(ns))

	host := os.Getenv("KUBERNETES_SERVICE_HOST")
	port := os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		log.Printf("No KUBERNETES_SERVICE_HOST/PORT set, skipping AppProject check")
		return nil
	}

	apiURL := fmt.Sprintf("https://%s:%s/apis/argoproj.io/v1alpha1/namespaces/%s/appprojects/default",
		host, port, namespace)

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caCert, err := os.ReadFile(saCACertPath); err == nil {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(caCert)
		tlsConfig.RootCAs = pool
	} else {
		tlsConfig.InsecureSkipVerify = true //nolint:gosec // fallback for missing CA
	}

	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: tlsConfig},
	}

	bearerToken := strings.TrimSpace(string(token))
	log.Printf("Waiting for default AppProject in namespace %s ...", namespace)

	for attempt := 0; attempt < initMaxRetries; attempt++ {
		if attempt > 0 {
			log.Printf("AppProject check attempt %d/%d, waiting %v...",
				attempt+1, initMaxRetries, initRetryInterval)
			time.Sleep(initRetryInterval)
		}

		req, err := http.NewRequest("GET", apiURL, nil)
		if err != nil {
			log.Printf("Failed to create request: %v", err)
			continue
		}
		req.Header.Set("Authorization", "Bearer "+bearerToken)

		resp, err := client.Do(req)
		if err != nil {
			log.Printf("AppProject check failed (attempt %d): %v", attempt+1, err)
			continue
		}
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusOK {
			log.Printf("Default AppProject exists in namespace %s", namespace)
			return nil
		}
		log.Printf("AppProject check returned %d (attempt %d)", resp.StatusCode, attempt+1)
	}

	return fmt.Errorf("default AppProject not found in namespace %s after %d attempts",
		namespace, initMaxRetries)
}

func writeInitChartPath(chartPath string) error {
	return os.WriteFile(filepath.Join(mustGetwd(), initChartPathFile), []byte(chartPath), 0600)
}

func readInitChartPath() (string, bool) {
	data, err := os.ReadFile(filepath.Join(mustGetwd(), initChartPathFile))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}

// argoCDHealthURL returns the ArgoCD server health endpoint URL.
// Uses VP_CMP_ARGOCD_SERVER env var if set, otherwise auto-detects
// from the Kubernetes service env vars injected into the pod
// (e.g. VP_GITOPS_SERVER_SERVICE_HOST / _SERVICE_PORT_HTTPS).
func argoCDHealthURL() string {
	if server := os.Getenv("VP_CMP_ARGOCD_SERVER"); server != "" {
		return fmt.Sprintf("https://%s/healthz", server)
	}

	if host, port := discoverArgoCDServer(); host != "" {
		return fmt.Sprintf("https://%s:%s/healthz", host, port)
	}

	return fmt.Sprintf("https://%s.openshift-gitops.svc:443/healthz", defaultArgoCDServerName)
}

// discoverArgoCDServer finds the ArgoCD server host and port from
// Kubernetes-injected service env vars. It looks for *_SERVER_SERVICE_HOST
// where the name contains GITOPS but excludes repo-server, dex-server, etc.
func discoverArgoCDServer() (host, port string) {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.HasSuffix(k, "_SERVER_SERVICE_HOST") {
			continue
		}
		if !strings.Contains(k, "GITOPS") {
			continue
		}
		// Skip repo-server, dex-server, metrics services
		upper := strings.ToUpper(k)
		if strings.Contains(upper, "REPO_SERVER") ||
			strings.Contains(upper, "DEX_SERVER") ||
			strings.Contains(upper, "METRICS") {
			continue
		}

		host = os.Getenv(k)
		prefix := strings.TrimSuffix(k, "_SERVICE_HOST")
		port = os.Getenv(prefix + "_SERVICE_PORT_HTTPS")
		if port == "" {
			port = os.Getenv(prefix + "_SERVICE_PORT")
		}
		if port == "" {
			port = "443"
		}
		log.Printf("Discovered ArgoCD server from env: %s=%s:%s", k, host, port)
		return host, port
	}
	return "", ""
}

// waitForArgoCDHealthy polls the ArgoCD server /healthz endpoint until
// it returns HTTP 200 or retries are exhausted.
func waitForArgoCDHealthy() error {
	healthURL := argoCDHealthURL()
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // cluster-internal self-signed cert
		},
	}

	log.Printf("Waiting for ArgoCD health endpoint %s ...", healthURL)

	for attempt := 0; attempt < initMaxRetries; attempt++ {
		if attempt > 0 {
			log.Printf("ArgoCD health check attempt %d/%d, waiting %v...",
				attempt+1, initMaxRetries, initRetryInterval)
			time.Sleep(initRetryInterval)
		}

		resp, err := client.Get(healthURL)
		if err != nil {
			log.Printf("ArgoCD health check failed (attempt %d): %v", attempt+1, err)
			continue
		}
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusOK {
			log.Printf("ArgoCD is healthy!")
			return nil
		}
		log.Printf("ArgoCD health check returned %d (attempt %d)", resp.StatusCode, attempt+1)
	}

	return fmt.Errorf("ArgoCD health endpoint %s not ready after %d attempts", healthURL, initMaxRetries)
}

// resolveChartPath determines the chart location.
// Returns the chart path and an optional cleanup function.
func resolveChartPath(env map[string]string) (string, func()) {
	if url := env["PARAM_CHART_REPO_URL"]; url != "" {
		return pullChartFromRepo(env, url)
	}
	if url := env["PARAM_CHART_GIT_URL"]; url != "" {
		return cloneChartFromGit(env, url)
	}
	// Single-source: chart is in the pattern repo at the Application source path
	return mustGetwd(), nil
}

// helmRepoAlias returns a unique helm repo name derived from the temp directory
// so concurrent CMP runs do not collide on a fixed name.
func helmRepoAlias(dir string) string {
	base := filepath.Base(dir)
	suffix := strings.TrimPrefix(base, "cmp-chart-")
	if suffix == base {
		suffix = strings.TrimPrefix(base, "cmp-chart-git-")
	}
	return "_vp_" + suffix
}

func pullChartFromRepo(env map[string]string, repoURL string) (string, func()) {
	chartName := requireEnv(env, "PARAM_CHART_NAME")
	chartVersion := requireEnv(env, "PARAM_CHART_VERSION")

	dir, err := os.MkdirTemp("", "cmp-chart-*")
	if err != nil {
		log.Fatalf("mktemp: %v", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	if strings.HasPrefix(repoURL, "oci://") {
		runCmdFatal("helm", "pull", repoURL+"/"+chartName,
			"--version", chartVersion, "--untar", "-d", dir)
	} else {
		repoAlias := helmRepoAlias(dir)
		runCmdFatal("helm", "repo", "add", repoAlias, repoURL)
		runCmdFatal("helm", "repo", "update", repoAlias)
		runCmdFatal("helm", "pull", repoAlias+"/"+chartName,
			"--version", chartVersion, "--untar", "-d", dir)
	}
	return filepath.Join(dir, chartName), cleanup
}

// cloneChartFromGit shallow-fetches one ref from PARAM_CHART_GIT_URL.
// PARAM_CHART_GIT_REVISION should be a branch name, tag name, or commit SHA.
// For an ambiguous tag name, use refs/tags/<name> if fetch fails.
func cloneChartFromGit(env map[string]string, gitURL string) (string, func()) {
	rev := env["PARAM_CHART_GIT_REVISION"]
	if rev == "" {
		rev = "main"
	}

	dir, err := os.MkdirTemp("", "cmp-chart-git-*")
	if err != nil {
		log.Fatalf("mktemp: %v", err)
	}

	gitEnv, authCleanup := configureGitAuth(env, gitURL)

	cleanup := func() {
		if authCleanup != nil {
			authCleanup()
		}
		_ = os.RemoveAll(dir)
	}

	repoDir := filepath.Join(dir, "repo")
	runCmdFatalWithEnv(gitEnv, "git", "init", repoDir)
	runCmdFatalWithEnv(gitEnv, "git", "-C", repoDir, "remote", "add", "origin", gitURL)
	runCmdFatalWithEnv(gitEnv, "git", "-C", repoDir, "fetch", "--depth", "1", "origin", rev)
	runCmdFatalWithEnv(gitEnv, "git", "-C", repoDir, "checkout", "FETCH_HEAD")

	return repoDir, cleanup
}

// configureGitAuth reads credentials from the mounted secret directory and
// returns extra environment variables for git commands and a cleanup function.
func configureGitAuth(env map[string]string, gitURL string) ([]string, func()) {
	credDir := env["PARAM_GIT_CREDENTIALS_PATH"]
	if credDir == "" {
		credDir = defaultGitCredentialsDir
	}

	if _, err := os.Stat(credDir); err != nil {
		return nil, nil
	}

	// SSH key auth
	if sshKey, err := os.ReadFile(filepath.Join(credDir, "sshPrivateKey")); err == nil {
		return configureSSHAuth(sshKey)
	}

	// Username + password (token) auth
	userBytes, userErr := os.ReadFile(filepath.Join(credDir, "username"))
	passBytes, passErr := os.ReadFile(filepath.Join(credDir, "password"))
	if userErr == nil && passErr == nil {
		return configureNetrcAuth(gitURL, strings.TrimSpace(string(userBytes)), strings.TrimSpace(string(passBytes)))
	}

	// GitHub App — not yet supported
	if _, err := os.ReadFile(filepath.Join(credDir, "githubAppPrivateKey")); err == nil {
		log.Printf("WARNING: GitHub App credentials detected but not yet supported for chart git clone")
	}

	return nil, nil
}

func configureSSHAuth(sshKey []byte) ([]string, func()) {
	f, err := os.CreateTemp("", "cmp-ssh-key-*")
	if err != nil {
		log.Printf("WARNING: could not create temp SSH key file: %v", err)
		return nil, nil
	}
	if _, err := f.Write(sshKey); err != nil {
		log.Printf("WARNING: could not write SSH key: %v", err)
		_ = f.Close()
		return nil, nil
	}
	_ = f.Close()
	if err := os.Chmod(f.Name(), 0600); err != nil {
		log.Printf("WARNING: could not chmod SSH key: %v", err)
		return nil, nil
	}

	sshCmd := fmt.Sprintf("ssh -i %s -o StrictHostKeyChecking=no", f.Name())
	log.Printf("configured SSH auth for git clone")
	return []string{"GIT_SSH_COMMAND=" + sshCmd}, func() { _ = os.Remove(f.Name()) }
}

func configureNetrcAuth(gitURL, username, password string) ([]string, func()) {
	host := extractHost(gitURL)
	if host == "" {
		log.Printf("WARNING: could not extract host from %q for .netrc", gitURL)
		return nil, nil
	}

	f, err := os.CreateTemp("", "cmp-netrc-*")
	if err != nil {
		log.Printf("WARNING: could not create temp .netrc file: %v", err)
		return nil, nil
	}
	content := fmt.Sprintf("machine %s login %s password %s\n", host, username, password)
	if _, err := f.WriteString(content); err != nil {
		log.Printf("WARNING: could not write .netrc: %v", err)
		_ = f.Close()
		return nil, nil
	}
	_ = f.Close()
	if err := os.Chmod(f.Name(), 0600); err != nil {
		log.Printf("WARNING: could not chmod .netrc: %v", err)
		return nil, nil
	}

	log.Printf("configured HTTP auth for git clone (host=%s)", host)
	netrcEnv := "NETRC=" + f.Name()
	return []string{netrcEnv}, func() { _ = os.Remove(f.Name()) }
}

func extractHost(gitURL string) string {
	// Handle SCP-style URLs: git@github.com:org/repo.git
	if strings.Contains(gitURL, "://") {
		u, err := url.Parse(gitURL)
		if err != nil {
			return ""
		}
		return u.Hostname()
	}
	// SCP-style: user@host:path
	if at := strings.Index(gitURL, "@"); at >= 0 {
		rest := gitURL[at+1:]
		if colon := strings.Index(rest, ":"); colon >= 0 {
			return rest[:colon]
		}
	}
	return ""
}

// buildValueFileArgs builds the -f arguments for helm from PARAM_VALUE_FILES.
// Returns the args slice and an optional cleanup function for the inline values temp file.
func buildValueFileArgs(env map[string]string, repoRoot string) ([]string, func()) {
	var args []string
	if vf := env["PARAM_VALUE_FILES"]; vf != "" {
		for _, line := range strings.Split(vf, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			line = strings.TrimPrefix(line, "/")
			path := filepath.Join(repoRoot, line)
			if _, err := os.Stat(path); err == nil {
				args = append(args, "-f", path)
			}
		}
	}

	var cleanup func()
	if inline := env["PARAM_INLINE_VALUES"]; inline != "" {
		f, err := os.CreateTemp("", "cmp-inline-*.yaml")
		if err != nil {
			log.Fatalf("mktemp inline: %v", err)
		}
		if _, err := f.WriteString(inline); err != nil {
			log.Fatalf("write inline: %v", err)
		}
		_ = f.Close()
		args = append(args, "-f", f.Name())
		cleanup = func() { _ = os.Remove(f.Name()) }
	}

	return args, cleanup
}

// helmSetFromEnv returns flat key=value pairs for Helm --set-string from
// env keys containing "." (Argo CD plugin.env entries like global.repoURL).
// System env vars (HOME, PATH, etc.) never contain dots, so the scan is safe.
func helmSetFromEnv(env map[string]string) map[string]string {
	merged := make(map[string]string)
	for k, v := range env {
		if strings.Contains(k, ".") {
			merged[k] = v
		}
	}
	return merged
}

// buildSetArgs builds the --set/--set-string arguments from env keys
// containing a "." (e.g., global.repoURL from plugin.env).
func buildSetArgs(env map[string]string) []string {
	args := []string{"--set", "global.namespace=" + envDefault(env, "ARGOCD_APP_NAMESPACE", "default")}

	merged := helmSetFromEnv(env)
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--set-string", k+"="+merged[k])
	}

	return args
}

// resolveSharedValueFiles uses the pkg/values library to resolve
// clusterGroup.sharedValueFiles from the value files in the repo.
func resolveSharedValueFiles(env map[string]string, repoRoot string, vfArgs []string) []string {
	// Build the list of value file paths (absolute) from vfArgs
	var valueFiles []string
	for i := 0; i < len(vfArgs); i += 2 {
		if i+1 < len(vfArgs) {
			valueFiles = append(valueFiles, vfArgs[i+1])
		}
	}

	templateParams := helmSetFromEnv(env)

	// Merge the value files to extract sharedValueFiles
	helmValues, err := values.MergeHelmValues(valueFiles...)
	if err != nil {
		log.Printf("Could not merge value files: %v", err)
		return nil
	}

	sharedValueFiles := values.GetClusterGroupValue("sharedValueFiles", helmValues)
	if sharedValueFiles == nil {
		log.Printf("No sharedValueFiles found")
		return nil
	}

	val, ok := sharedValueFiles.([]any)
	if !ok {
		log.Printf("sharedValueFiles is not a list: %v", sharedValueFiles)
		return nil
	}

	// Convert template parameters to nested map for Helm templating
	valueMap := values.DotPathToNestedMap(templateParams)

	var result []string
	for i, v := range val {
		str, ok := v.(string)
		if !ok {
			log.Printf("sharedValueFiles[%d] is not a string: %v", i, v)
			continue
		}

		templatedString, err := values.HelmTpl(str, valueFiles, valueMap)
		if err != nil {
			log.Printf("Failed to render sharedValueFile %q: %v", str, err)
			continue
		}

		// Resolve to absolute path in repo
		rpath := strings.TrimPrefix(templatedString, "/")
		absPath := filepath.Join(repoRoot, rpath)
		if _, err := os.Stat(absPath); err == nil {
			result = append(result, "-f", absPath)
			log.Printf("resolved sharedValueFile -> %s", rpath)
		}
	}

	return result
}

func helmDepBuild(chartPath string) {
	cmd := exec.Command("helm", "dependency", "build", chartPath)
	cmd.Stderr = os.Stderr
	_ = cmd.Run() // ignore errors, same as the bash script
}

func runHelmTemplate(chartPath string, env map[string]string, vfArgs, setArgs, sharedVFArgs []string) {
	args := []string{
		"template",
		envDefault(env, "ARGOCD_APP_NAME", "release"),
		chartPath,
		"--namespace", envDefault(env, "ARGOCD_APP_NAMESPACE", "default"),
		"--include-crds",
	}
	args = append(args, vfArgs...)
	args = append(args, setArgs...)
	args = append(args, sharedVFArgs...)

	cmd := exec.Command("helm", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		log.Fatalf("helm template failed: %v", err)
	}
}

func runCmdFatal(name string, args ...string) {
	runCmdFatalWithEnv(nil, name, args...)
}

func runCmdFatalWithEnv(extraEnv []string, name string, args ...string) {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	if err := cmd.Run(); err != nil {
		log.Fatalf("%s %s: %v", name, strings.Join(args, " "), err)
	}
}

func requireEnv(env map[string]string, key string) string {
	v := env[key]
	if v == "" {
		log.Fatalf("%s is required but not set", key)
	}
	return v
}

func envDefault(env map[string]string, key, def string) string {
	if v := env[key]; v != "" {
		return v
	}
	return def
}

func checkArgs() string {
	if len(os.Args) <= 1 {
		fmt.Fprintf(os.Stderr, "Usage: %s <init|generate>\n", os.Args[0])
		os.Exit(1)
	}
	subcmd := os.Args[1]
	if subcmd != "init" && subcmd != "generate" {
		fmt.Fprintf(os.Stderr, "Usage: %s <init|generate>\n", os.Args[0])
		os.Exit(1)
	}
	return subcmd
}
