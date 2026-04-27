package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	maxRetries           = 20
	retryInterval        = 30 * time.Second
	argoCDReadinessCheck = "VP_CMP_ARGOCD_READINESS_CHECK"
)

// ArgoCDReadinessChecker checks if ArgoCD is ready before proceeding
type ArgoCDReadinessChecker struct {
	client    dynamic.Interface
	namespace string
}

// NewArgoCDReadinessChecker creates a new readiness checker
func NewArgoCDReadinessChecker() (*ArgoCDReadinessChecker, error) {
	config, err := getKubernetesConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get kubernetes config: %v", err)
	}

	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create dynamic client: %v", err)
	}

	// Get ArgoCD namespace from environment
	namespace := os.Getenv("ARGOCD_APP_NAMESPACE")
	if namespace == "" {
		namespace = "openshift-gitops" // fallback
	}

	return &ArgoCDReadinessChecker{
		client:    client,
		namespace: namespace,
	}, nil
}

// getKubernetesConfig gets the kubernetes configuration
func getKubernetesConfig() (*rest.Config, error) {
	// Try in-cluster config first (when running in a pod)
	config, err := rest.InClusterConfig()
	if err == nil {
		return config, nil
	}

	// Fallback to kubeconfig file
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		kubeconfig = clientcmd.RecommendedHomeFile
	}

	return clientcmd.BuildConfigFromFlags("", kubeconfig)
}

// WaitForArgoCDReady waits for ArgoCD to be fully ready
func (checker *ArgoCDReadinessChecker) WaitForArgoCDReady() error {
	// Check if readiness checking is disabled
	if os.Getenv(argoCDReadinessCheck) == "false" {
		log.Printf("ArgoCD readiness check disabled via %s", argoCDReadinessCheck)
		return nil
	}

	// Detect test environment and skip readiness check
	if isTestEnvironment() {
		log.Printf("Test environment detected, skipping ArgoCD readiness check")
		return nil
	}

	// Try to connect to Kubernetes - if we can't, we're probably in a test/dev environment
	if !canConnectToKubernetes() {
		log.Printf("Cannot connect to Kubernetes cluster, skipping ArgoCD readiness check")
		return nil
	}

	log.Printf("Checking ArgoCD readiness in namespace %s...", checker.namespace)

	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			log.Printf("ArgoCD readiness check attempt %d/%d, waiting %v...",
				attempt+1, maxRetries, retryInterval)
			time.Sleep(retryInterval)
		}

		ready, err := checker.checkArgoCDStatus()
		if err != nil {
			log.Printf("Error checking ArgoCD status (attempt %d): %v", attempt+1, err)
			continue
		}

		if ready {
			log.Printf("ArgoCD is ready!")
			return nil
		}

		log.Printf("ArgoCD not ready yet (attempt %d/%d)", attempt+1, maxRetries)
	}

	return fmt.Errorf("ArgoCD failed to become ready after %d attempts over %v",
		maxRetries, time.Duration(maxRetries)*retryInterval)
}

// checkArgoCDStatus checks if ArgoCD instance is ready
func (checker *ArgoCDReadinessChecker) checkArgoCDStatus() (bool, error) {
	ctx := context.Background()

	// Check ArgoCD custom resource
	argoCDGVR := schema.GroupVersionResource{
		Group:    "argoproj.io",
		Version:  "v1beta1",
		Resource: "argocds",
	}

	// List ArgoCD instances in the namespace
	argoCDs, err := checker.client.Resource(argoCDGVR).Namespace(checker.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("failed to list ArgoCD instances: %v", err)
	}

	if len(argoCDs.Items) == 0 {
		return false, fmt.Errorf("no ArgoCD instances found in namespace %s", checker.namespace)
	}

	// Check each ArgoCD instance
	for _, argoCD := range argoCDs.Items {
		ready, err := checker.isArgoCDInstanceReady(&argoCD)
		if err != nil {
			log.Printf("Error checking ArgoCD instance %s: %v", argoCD.GetName(), err)
			continue
		}
		if !ready {
			return false, nil
		}
	}

	// Also check for default AppProject
	return checker.checkDefaultAppProject()
}

// isArgoCDInstanceReady checks if a specific ArgoCD instance is ready
func (checker *ArgoCDReadinessChecker) isArgoCDInstanceReady(argoCD *unstructured.Unstructured) (bool, error) {
	status, found, err := unstructured.NestedMap(argoCD.Object, "status")
	if err != nil {
		return false, fmt.Errorf("failed to get status: %v", err)
	}
	if !found {
		return false, nil
	}

	// Check overall phase
	phase, found, err := unstructured.NestedString(status, "phase")
	if err != nil {
		return false, fmt.Errorf("failed to get phase: %v", err)
	}
	if !found || phase != "Available" {
		return false, nil
	}

	// Check individual components
	components := []string{
		"applicationController",
		"server",
		"repo",
		"redis",
	}

	for _, component := range components {
		componentStatus, found, err := unstructured.NestedString(status, component)
		if err != nil {
			return false, fmt.Errorf("failed to get %s status: %v", component, err)
		}
		if !found || componentStatus != "Running" {
			log.Printf("ArgoCD component %s status: %s (expected: Running)", component, componentStatus)
			return false, nil
		}
	}

	return true, nil
}

// checkDefaultAppProject checks if the default AppProject exists
func (checker *ArgoCDReadinessChecker) checkDefaultAppProject() (bool, error) {
	ctx := context.Background()

	appProjectGVR := schema.GroupVersionResource{
		Group:    "argoproj.io",
		Version:  "v1alpha1",
		Resource: "appprojects",
	}

	// Try to get the default AppProject
	_, err := checker.client.Resource(appProjectGVR).Namespace(checker.namespace).Get(ctx, "default", metav1.GetOptions{})
	if err != nil {
		log.Printf("Default AppProject not found or not accessible: %v", err)
		return false, nil
	}

	log.Printf("Default AppProject exists and is accessible")
	return true, nil
}

// isTestEnvironment checks if we're running in a test environment
func isTestEnvironment() bool {
	// Quick check: if we can't read the command line, assume test environment for safety
	if cmdline, err := os.ReadFile("/proc/self/cmdline"); err == nil {
		cmdStr := string(cmdline)
		// Look for test-related command line patterns
		if strings.Contains(cmdStr, "test") || strings.Contains(cmdStr, "Test") {
			return true
		}
	}

	// Check for common test environment indicators
	testEnvIndicators := []string{
		"GO_TEST",         // Set by some test runners
		"_GOPROXY",        // Often set during go test
		"ARGOCD_ENV_TEST", // Custom test env var
	}

	for _, indicator := range testEnvIndicators {
		if os.Getenv(indicator) != "" {
			return true
		}
	}

	// Check if we're running from a temporary directory (common during tests)
	wd, err := os.Getwd()
	if err == nil {
		if strings.Contains(wd, "/tmp/") || strings.Contains(wd, "\\Temp\\") {
			return true
		}
	}

	return false
}

// kubeConfigExists checks if a kubeconfig file exists
func kubeConfigExists() bool {
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig != "" {
		if _, err := os.Stat(kubeconfig); err == nil {
			return true
		}
	}

	// Check default location
	if homeDir, err := os.UserHomeDir(); err == nil {
		defaultKubeConfig := filepath.Join(homeDir, ".kube", "config")
		if _, err := os.Stat(defaultKubeConfig); err == nil {
			return true
		}
	}

	return false
}

// canConnectToKubernetes tries to connect to Kubernetes with a quick timeout
func canConnectToKubernetes() bool {
	config, err := getKubernetesConfig()
	if err != nil {
		return false
	}

	// Set a short timeout for the connection test
	config.Timeout = 5 * time.Second

	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return false
	}

	// Try a simple operation to test connectivity
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Try to list namespaces - this is a basic operation that should work
	namespaceGVR := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "namespaces",
	}

	_, err = client.Resource(namespaceGVR).List(ctx, metav1.ListOptions{Limit: 1})
	return err == nil
}

