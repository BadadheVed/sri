package introspect

import (
	"context"

	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/pullsecrets"
)

// PullSecretCandidates is what list_pull_secret_candidates returns: names only.
// Candidates are the image pull secret names Pods and ServiceAccounts in the
// namespace already use (at most pullsecrets.MaxCandidates), without those on
// the Deployment when one is named; AlreadyOnDeployment lists those.
type PullSecretCandidates struct {
	Namespace           string   `json:"namespace"`
	Deployment          string   `json:"deployment,omitempty"`
	Candidates          []string `json:"candidates"`
	AlreadyOnDeployment []string `json:"already_on_deployment,omitempty"`
}

// ListPullSecretCandidates reports the pull secret names set_image_pull_secret
// could offer for deployment (optional) in namespace. It never reads a Secret.
func ListPullSecretCandidates(ctx context.Context, clientset kubernetes.Interface, namespace, deployment string) (PullSecretCandidates, error) {
	out := PullSecretCandidates{Namespace: namespace, Deployment: deployment}
	if deployment != "" {
		present, err := pullsecrets.OnDeployment(ctx, clientset, namespace, deployment)
		if err != nil {
			return PullSecretCandidates{}, err
		}
		if len(present) > 0 {
			out.AlreadyOnDeployment = present
		}
	}
	candidates, err := pullsecrets.Candidates(ctx, clientset, namespace, deployment)
	if err != nil {
		return PullSecretCandidates{}, err
	}
	out.Candidates = candidates
	return out, nil
}
