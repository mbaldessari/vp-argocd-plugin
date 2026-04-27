package main

import (
	"context"
	"fmt"
	"log"
	"os"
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