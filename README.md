# Overview

vp-argocd-plugin is an ArgoCD Config Management Plugin (CMP) called
helm-shared-valuefiles. It replaces ArgoCD's built-in Helm rendering with a
two-pass process that supports dynamic, templated value file selection.

The key feature being clusterGroup.sharedValueFiles, where file paths can contain
Helm template expressions (e.g., values-{{ $.Values.global.clusterPlatform }}.yaml).

It is built for the Validated Patterns framework, where a single pattern repo
must render differently per cluster based on platform, region, and cluster
role.

## How It Works

### Execution Flow (cmd/generate/main.go)

ArgoCD invokes /usr/local/bin/vp-argocd-plugin generate. The plugin then:

1. Loads environment: ArgoCD passes plugin parameters as ARGOCD_ENV\_*vars.
   The plugin strips the prefix to get PARAM\_* names, and also keeps standard ARGOCD_APP\_\* vars.
1. Resolves the chart location — Three modes, checked in order:

- PARAM_CHART_REPO_URL set: pulls from a Helm repo (OCI or traditional)
- PARAM_CHART_GIT_URL set: shallow-clones from a Git repo
- Neither: uses the local working directory (single-source pattern repo)

1. Builds -f arguments from PARAM_VALUE_FILES (newline-separated paths, resolved relative to the git repo root, missing files silently skipped) and PARAM_INLINE_VALUES (raw YAML written to a temp file).
1. Builds --set-string arguments from two sources merged together:

- PARAM_HELM_SET (newline-separated key=value lines)
- Any environment variable whose key contains a . (ArgoCD plugin.env entries like global.repoURL)
- Also always sets global.namespace from ARGOCD_APP_NAMESPACE
- Keys are sorted for deterministic output.

1. Resolves sharedValueFiles (the core feature):

- Merges all value files collected so far using patterns-operator/pkg/values.MergeHelmValues()
- Extracts the clusterGroup.sharedValueFiles list from the merged values
- Templates each entry through Helm's template engine with the current parameters as context
- Resolves each result to an absolute path; skips files that don't exist
- Returns additional -f arguments for the resolved files

1. Runs helm dependency build (errors ignored for compatibility).
1. Runs helm template with the release name from ARGOCD_APP_NAME, the chart path, --include-crds, and all the -f / --set / --set-string arguments assembled above. Output goes to stdout for ArgoCD to consume.

### Chart Source Details

- Helm repo pull: For OCI registries (oci://...), runs helm pull directly. For
  traditional repos, adds a uniquely-aliased repo (*vp*<suffix>) to avoid
  collisions between concurrent CMP runs, updates, and pulls.
- Git clone: Uses git init + git fetch --depth 1 for a shallow clone.
  PARAM_CHART_GIT_REVISION defaults to main and can be a branch, tag, or commit
  SHA.

### Parameters

| Parameter | Purpose |
| ----------- | --------- |
| PARAM_CHART_REPO_URL | Helm repo URL or OCI registry |
| PARAM_CHART_NAME | Chart name (required with REPO_URL) |
| PARAM_CHART_VERSION | Chart version (required with REPO_URL) |
| PARAM_CHART_GIT_URL | Git URL for chart source |
| PARAM_CHART_GIT_REVISION | Git ref — branch, tag, or SHA (default: main) |
| PARAM_VALUE_FILES | Newline-separated value file paths |
| PARAM_INLINE_VALUES | Raw YAML passed as an inline values file |
| PARAM_HELM_SET | Newline-separated key=value for --set-string |
