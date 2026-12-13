// Package pullsecrets computes the image pull secret NAMES set_image_pull_secret
// may add to a Deployment. It is one pure function with three callers: the
// backend (the Slack dropdown), the list_pull_secret_candidates read tool and
// the executor, which recomputes the set before it patches and refuses any
// name outside it. It never reads a Secret: SAGE has no access to Secrets, so
// a candidate is only a name some Pod or ServiceAccount in the namespace
// already uses for pulling images.
package pullsecrets

import (
	"context"
	"errors"
	"fmt"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

// MaxCandidates caps the set (Slack's static_select allows 100; a short list
// is easier to choose from).
const MaxCandidates = 25

// Bounds on the list calls: pages of listPageSize, at most listMaxPages of
// them per resource. A namespace bigger than that is read in part, which can
// only leave a name out (the executor then refuses it), never add one.
const (
	listPageSize = 500
	listMaxPages = 10
)

// Candidates returns the imagePullSecrets names found on Pods and on
// ServiceAccounts in namespace, de-duplicated and sorted, without the names
// already on deploymentName's pod template, at most MaxCandidates. An empty
// deploymentName subtracts nothing. A Deployment that cannot be read is an
// error; an empty result is not.
func Candidates(ctx context.Context, client kubernetes.Interface, namespace, deploymentName string) ([]string, error) {
	if namespace == "" {
		return nil, errors.New("pull secret candidates: namespace is required")
	}
	present := map[string]bool{}
	if deploymentName != "" {
		names, err := OnDeployment(ctx, client, namespace, deploymentName)
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			present[n] = true
		}
	}

	found := map[string]bool{}
	add := func(name string) {
		if ValidName(name) && !present[name] {
			found[name] = true
		}
	}

	opts := metav1.ListOptions{Limit: listPageSize}
	for page := 0; page < listMaxPages; page++ {
		pods, err := client.CoreV1().Pods(namespace).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("pull secret candidates: list pods in %s: %w", namespace, err)
		}
		for i := range pods.Items {
			for _, ref := range pods.Items[i].Spec.ImagePullSecrets {
				add(ref.Name)
			}
		}
		if pods.Continue == "" {
			break
		}
		opts.Continue = pods.Continue
	}

	opts = metav1.ListOptions{Limit: listPageSize}
	for page := 0; page < listMaxPages; page++ {
		sas, err := client.CoreV1().ServiceAccounts(namespace).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("pull secret candidates: list serviceaccounts in %s: %w", namespace, err)
		}
		for i := range sas.Items {
			for _, ref := range sas.Items[i].ImagePullSecrets {
				add(ref.Name)
			}
		}
		if sas.Continue == "" {
			break
		}
		opts.Continue = sas.Continue
	}

	out := make([]string, 0, len(found))
	for n := range found {
		out = append(out, n)
	}
	sort.Strings(out)
	if len(out) > MaxCandidates {
		out = out[:MaxCandidates]
	}
	return out, nil
}

// OnDeployment returns the imagePullSecrets names on the Deployment's pod
// template, in their order.
func OnDeployment(ctx context.Context, client kubernetes.Interface, namespace, deploymentName string) ([]string, error) {
	d, err := client.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("pull secret candidates: get deployment %s/%s: %w", namespace, deploymentName, err)
	}
	out := make([]string, 0, len(d.Spec.Template.Spec.ImagePullSecrets))
	for _, ref := range d.Spec.Template.Spec.ImagePullSecrets {
		out = append(out, ref.Name)
	}
	return out, nil
}

// ValidName reports whether name can be a Secret's name (a DNS-1123 subdomain).
func ValidName(name string) bool {
	return name != "" && len(validation.IsDNS1123Subdomain(name)) == 0
}

// Contains reports whether name is one of candidates.
func Contains(candidates []string, name string) bool {
	for _, c := range candidates {
		if c == name {
			return true
		}
	}
	return false
}
