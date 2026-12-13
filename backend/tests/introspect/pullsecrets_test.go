package introspect_test

import (
	"context"
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/introspect"
)

func pullSecretCluster() *fake.Clientset {
	return fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				ImagePullSecrets: []corev1.LocalObjectReference{{Name: "old"}},
			}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "shop"},
			Spec:       corev1.PodSpec{ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}, {Name: "old"}}},
		},
		&corev1.ServiceAccount{
			ObjectMeta:       metav1.ObjectMeta{Name: "default", Namespace: "shop"},
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "ghcr"}},
		},
	)
}

func TestListPullSecretCandidates_ForADeployment(t *testing.T) {
	cs := pullSecretCluster()
	got, err := introspect.ListPullSecretCandidates(context.Background(), cs, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	want := introspect.PullSecretCandidates{
		Namespace: "shop", Deployment: "web",
		Candidates: []string{"ghcr", "regcred"}, AlreadyOnDeployment: []string{"old"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for _, a := range cs.Actions() {
		if a.GetResource().Resource == "secrets" || (a.GetVerb() != "get" && a.GetVerb() != "list") {
			t.Fatalf("list_pull_secret_candidates made a %s call on %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

func TestListPullSecretCandidates_WithoutADeployment(t *testing.T) {
	got, err := introspect.ListPullSecretCandidates(context.Background(), pullSecretCluster(), "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Candidates, []string{"ghcr", "old", "regcred"}) || got.AlreadyOnDeployment != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestListPullSecretCandidates_NoneIsAnEmptyListNotNull(t *testing.T) {
	got, err := introspect.ListPullSecretCandidates(context.Background(), fake.NewSimpleClientset(), "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Candidates == nil || len(got.Candidates) != 0 {
		t.Fatalf("candidates = %#v, want an empty list", got.Candidates)
	}
}

func TestListPullSecretCandidates_MissingDeploymentIsAnError(t *testing.T) {
	if _, err := introspect.ListPullSecretCandidates(context.Background(), pullSecretCluster(), "shop", "gone"); err == nil {
		t.Fatal("want an error")
	}
}
