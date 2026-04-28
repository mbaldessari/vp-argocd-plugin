package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	defaultMaxOperationRetries = 20
	defaultOperationRetryDelay = 30 * time.Second
)

// RetryConfig holds configuration for retry logic
type RetryConfig struct {
	MaxRetries int
	RetryDelay time.Duration
	Enabled    bool
}

// getRetryConfig gets retry configuration from environment variables
func getRetryConfig() RetryConfig {
	config := RetryConfig{
		MaxRetries: defaultMaxOperationRetries,
		RetryDelay: defaultOperationRetryDelay,
		Enabled:    true,
	}

	// Check if retry is disabled
	if os.Getenv("VP_CMP_DISABLE_RETRY") == "true" {
		config.Enabled = false
		return config
	}

	// Get max retries from environment
	if retriesStr := os.Getenv("VP_CMP_MAX_RETRIES"); retriesStr != "" {
		if retries, err := strconv.Atoi(retriesStr); err == nil && retries >= 0 {
			config.MaxRetries = retries
		}
	}

	// Get retry delay from environment
	if delayStr := os.Getenv("VP_CMP_RETRY_DELAY_SECONDS"); delayStr != "" {
		if delaySec, err := strconv.Atoi(delayStr); err == nil && delaySec > 0 {
			config.RetryDelay = time.Duration(delaySec) * time.Second
		}
	}

	return config
}

// executeWithRetry executes a function with retry logic
func executeWithRetry(operation func() error, config RetryConfig, operationName string) error {
	if !config.Enabled {
		log.Printf("Retry disabled for %s, executing once", operationName)
		return operation()
	}

	var lastErr error
	for attempt := 0; attempt <= config.MaxRetries; attempt++ {
		if attempt > 0 {
			log.Printf("Retrying %s (attempt %d/%d) after %v delay...",
				operationName, attempt, config.MaxRetries, config.RetryDelay)
			time.Sleep(config.RetryDelay)
		}

		err := operation()
		if err == nil {
			if attempt > 0 {
				log.Printf("Operation %s succeeded on attempt %d", operationName, attempt+1)
			}
			return nil
		}

		lastErr = err
		log.Printf("Operation %s failed on attempt %d: %v", operationName, attempt+1, err)

		// Check if this is a retriable error
		if !isRetriableError(err) {
			log.Printf("Error is not retriable, stopping retry attempts")
			break
		}
	}

	return fmt.Errorf("operation %s failed after %d attempts: %v",
		operationName, config.MaxRetries+1, lastErr)
}

// isRetriableError determines if an error is worth retrying
func isRetriableError(err error) bool {
	if err == nil {
		return false
	}

	errorString := err.Error()

	// Retriable errors - typically temporary issues
	retriablePatterns := []string{
		"connection refused",
		"timeout",
		"temporary failure",
		"server unavailable",
		"ArgoCD failed to become ready",
		"no ArgoCD instances found",
		"Default AppProject not found",
		"failed to list ArgoCD instances",
		"failed to get kubernetes config",
	}

	for _, pattern := range retriablePatterns {
		if containsIgnoreCase(errorString, pattern) {
			return true
		}
	}

	return false
}

// containsIgnoreCase checks if a string contains a substring (case-insensitive)
func containsIgnoreCase(s, substr string) bool {
	return len(s) >= len(substr) &&
		   stringToLower(s[:len(substr)]) == stringToLower(substr) ||
		   (len(s) > len(substr) && containsIgnoreCase(s[1:], substr))
}

// stringToLower converts string to lowercase (simple implementation)
func stringToLower(s string) string {
	result := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			result[i] = c + 32
		} else {
			result[i] = c
		}
	}
	return string(result)
}

// mainWithRetry wraps the main plugin logic with retry capability
func mainWithRetry() error {
	// ArgoCD CMP prefixes plugin env vars with ARGOCD_ENV_.
	// Map them back to the unprefixed names.
	env := loadEnv()

	repoRoot := gitRepoRoot()
	log.Printf("REPO_ROOT=%s pwd=%s", repoRoot, mustGetwd())
	log.Printf("PARAM_CHART_REPO_URL=%s", env["PARAM_CHART_REPO_URL"])
	log.Printf("PARAM_VALUE_FILES=%s", env["PARAM_VALUE_FILES"])

	var chartPath string
	var cleanupChart func()

	if cachedPath, ok := readInitChartPath(); ok {
		chartPath = cachedPath
		log.Printf("Using chart prepared by init: %s", chartPath)
		if chartPath != mustGetwd() {
			tmpDir := filepath.Dir(chartPath)
			cleanupChart = func() { _ = os.RemoveAll(tmpDir) }
		}
	} else {
		log.Printf("No init chart marker found, downloading chart")
		chartPath, cleanupChart = resolveChartPath(env)
		helmDepBuild(chartPath)
	}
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
	runHelmTemplate(chartPath, env, vfArgs, setArgs, sharedVFArgs)

	return nil
}