package pullsecrets_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/pullsecrets"
)

func refs(names ...string) []corev1.LocalObjectReference {
	out := make([]corev1.LocalObjectReference, 0, len(names))
	for _, n := range names {
		out = append(out, corev1.LocalObjectReference{Name: n})
	}
	return out
}

func podWith(ns, name string, secrets ...string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       corev1.PodSpec{ImagePullSecrets: refs(secrets...)},
	}
}

func saWith(ns, name string, secrets ...string) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		ObjectMeta:       metav1.ObjectMeta{Name: name, Namespace: ns},
		ImagePullSecrets: refs(secrets...),
		// Mounted secrets are not pull secrets and never count.
		Secrets: []corev1.ObjectReference{{Name: "sa-token-not-a-pull-secret"}},
	}
}

func deploymentWith(ns, name string, secrets ...string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{ImagePullSecrets: refs(secrets...)},
		}},
	}
}

func TestCandidates_UnionOfPodsAndServiceAccountsMinusTheDeployment(t *testing.T) {
	cs := fake.NewSimpleClientset(
		deploymentWith("shop", "web", "already-there"),
		podWith("shop", "a", "regcred", "already-there"),
		podWith("shop", "b", "regcred", "ghcr"),
		podWith("shop", "c"),
		saWith("shop", "default", "dockerhub", "ghcr"),
		// Another namespace never counts.
		podWith("other", "x", "elsewhere"),
		saWith("other", "default", "elsewhere-sa"),
	)
	got, err := pullsecrets.Candidates(context.Background(), cs, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dockerhub", "ghcr", "regcred"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestCandidates_WithoutADeploymentNothingIsSubtracted(t *testing.T) {
	cs := fake.NewSimpleClientset(podWith("shop", "a", "regcred", "already-there"))
	got, err := pullsecrets.Candidates(context.Background(), cs, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"already-there", "regcred"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestCandidates_NoneFoundIsAnEmptyListNotAnError(t *testing.T) {
	cs := fake.NewSimpleClientset(deploymentWith("shop", "web"), podWith("shop", "a"))
	got, err := pullsecrets.Candidates(context.Background(), cs, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("candidates = %v, want none", got)
	}
}

func TestCandidates_CappedAt25(t *testing.T) {
	objs := []runtime.Object{deploymentWith("shop", "web")}
	for i := 0; i < 40; i++ {
		objs = append(objs, podWith("shop", fmt.Sprintf("p%02d", i), fmt.Sprintf("secret-%02d", i)))
	}
	got, err := pullsecrets.Candidates(context.Background(), fake.NewSimpleClientset(objs...), "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != pullsecrets.MaxCandidates || pullsecrets.MaxCandidates != 25 {
		t.Fatalf("got %d candidates (cap %d), want 25", len(got), pullsecrets.MaxCandidates)
	}
	if got[0] != "secret-00" || got[24] != "secret-24" {
		t.Fatalf("candidates = %v, want the first 25 in sorted order", got)
	}
}

func TestCandidates_InvalidNamesAreDropped(t *testing.T) {
	cs := fake.NewSimpleClientset(podWith("shop", "a", "", "Bad_Name", "ok"))
	got, err := pullsecrets.Candidates(context.Background(), cs, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ok"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestCandidates_MissingDeploymentIsAnError(t *testing.T) {
	cs := fake.NewSimpleClientset(podWith("shop", "a", "regcred"))
	if _, err := pullsecrets.Candidates(context.Background(), cs, "shop", "web"); err == nil {
		t.Fatal("want an error for a Deployment that does not exist")
	}
}

func TestCandidates_NeverReadsASecret(t *testing.T) {
	cs := fake.NewSimpleClientset(deploymentWith("shop", "web"), podWith("shop", "a", "regcred"), saWith("shop", "default", "ghcr"))
	if _, err := pullsecrets.Candidates(context.Background(), cs, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	for _, a := range cs.Actions() {
		if a.GetResource().Resource == "secrets" {
			t.Fatalf("Candidates made a %s call on secrets", a.GetVerb())
		}
		if v := a.GetVerb(); v != "get" && v != "list" {
			t.Fatalf("Candidates made a %s call", v)
		}
	}
}

func TestCandidates_RequiresANamespace(t *testing.T) {
	if _, err := pullsecrets.Candidates(context.Background(), fake.NewSimpleClientset(), "", ""); err == nil {
		t.Fatal("want an error without a namespace")
	}
}
