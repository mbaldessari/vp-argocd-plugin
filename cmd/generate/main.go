package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hybrid-cloud-patterns/patterns-operator/pkg/values"
)

// Set via -ldflags at build time.
var gitCommit = "unknown"

func main() {
	checkArgs()

	log.SetPrefix("VP_CMP: ")
	log.SetFlags(0)

	log.Printf("vp-argocd-plugin commit=%s", gitCommit)

	// ArgoCD CMP prefixes plugin env vars with ARGOCD_ENV_.
	// Map them back to the unprefixed names.
	env := loadEnv()

	repoRoot := gitRepoRoot()
	log.Printf("REPO_ROOT=%s pwd=%s", repoRoot, mustGetwd())
	log.Printf("PARAM_CHART_REPO_URL=%s", env["PARAM_CHART_REPO_URL"])
	log.Printf("PARAM_VALUE_FILES=%s", env["PARAM_VALUE_FILES"])

	// Determine chart location
	chartPath, cleanupChart := resolveChartPath(env)
	if cleanupChart != nil {
		defer cleanupChart()
	}

	// Build base helm arguments from plugin env
	vfArgs, inlineCleanup := buildValueFileArgs(env, repoRoot)
	if inlineCleanup != nil {
		defer inlineCleanup()
	}
	setArgs := buildSetArgs(env)

	// Pass 1: Resolve sharedValueFiles using the pkg/values library
	sharedVFArgs := resolveSharedValueFiles(env, repoRoot, vfArgs)

	// Pass 2: Full render with resolved sharedValueFiles
	helmDepBuild(chartPath)
	runHelmTemplate(chartPath, env, vfArgs, setArgs, sharedVFArgs)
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
	cleanup := func() { _ = os.RemoveAll(dir) }

	repoDir := filepath.Join(dir, "repo")
	runCmdFatal("git", "init", repoDir)
	runCmdFatal("git", "-C", repoDir, "remote", "add", "origin", gitURL)
	runCmdFatal("git", "-C", repoDir, "fetch", "--depth", "1", "origin", rev)
	runCmdFatal("git", "-C", repoDir, "checkout", "FETCH_HEAD")

	return repoDir, cleanup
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

// helmSetFromEnv returns flat key=value pairs for Helm --set-string from:
// - PARAM_HELM_SET (newline-separated key=value lines), and
// - env keys containing "." (Argo CD plugin.env); dot keys override PARAM_HELM_SET.
func helmSetFromEnv(env map[string]string) map[string]string {
	merged := make(map[string]string)
	if raw := strings.TrimSpace(env["PARAM_HELM_SET"]); raw != "" {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k == "" {
				continue
			}
			merged[k] = v
		}
	}
	for k, v := range env {
		if strings.Contains(k, ".") {
			merged[k] = v
		}
	}
	return merged
}

// buildSetArgs builds the --set/--set-string arguments from PARAM_HELM_SET and
// from env keys containing a "." (e.g., global.repoURL from plugin.env).
// System env vars (HOME, PATH, etc.) never contain dots, so the dot scan is safe.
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
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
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

func checkArgs() {
	// The binary supports a "generate" subcommand for CMP compatibility.
	// When run without args or with "generate", proceed normally.
	if len(os.Args) <= 1 {
		fmt.Fprintf(os.Stderr, "Usage: %s generate\n", os.Args[0])
		os.Exit(1)
	}
	if os.Args[1] != "generate" {
		fmt.Fprintf(os.Stderr, "Usage: %s generate\n", os.Args[0])
		os.Exit(1)
	}
}
