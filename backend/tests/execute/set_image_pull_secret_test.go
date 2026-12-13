package execute_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/execute"
)

func pullSecretRefs(names ...string) []corev1.LocalObjectReference {
	out := make([]corev1.LocalObjectReference, 0, len(names))
	for _, n := range names {
		out = append(out, corev1.LocalObjectReference{Name: n})
	}
	return out
}

// pullSecretFixture is Deployment "web" in "shop" with the given pull secrets
// on its pod template, plus a Pod and a ServiceAccount that use "regcred" and
// "ghcr", the two candidates.
func pullSecretFixture(onDeployment ...string) *fake.Clientset {
	replicas := int32(2)
	objs := []runtime.Object{
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					ImagePullSecrets: pullSecretRefs(onDeployment...),
					Containers:       []corev1.Container{{Name: "app", Image: "registry.example.com/private/web:1"}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "shop"},
			Spec:       corev1.PodSpec{ImagePullSecrets: pullSecretRefs("regcred")},
		},
		&corev1.ServiceAccount{
			ObjectMeta:       metav1.ObjectMeta{Name: "default", Namespace: "shop"},
			ImagePullSecrets: pullSecretRefs("ghcr"),
		},
	}
	return fake.NewSimpleClientset(objs...)
}

func deploymentWrites(cs *fake.Clientset) []string {
	var out []string
	for _, a := range cs.Actions() {
		if a.GetResource().Resource != "deployments" {
			continue
		}
		if p, ok := a.(k8stesting.PatchAction); ok {
			out = append(out, string(p.GetPatch()))
		}
		if v := a.GetVerb(); v == "update" || v == "create" || v == "delete" {
			out = append(out, v)
		}
	}
	return out
}

func pullSecretsOn(t *testing.T, cs *fake.Clientset) []string {
	t.Helper()
	d, err := cs.AppsV1().Deployments("shop").Get(context.Background(), "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range d.Spec.Template.Spec.ImagePullSecrets {
		out = append(out, r.Name)
	}
	return out
}

func setPullSecret(cs *fake.Clientset, deployment, secret string) error {
	return execute.NewExecutor(cs).SetImagePullSecret(context.Background(), "shop", deployment, secret)
}

func TestSetImagePullSecret_AddsToAnEmptyList(t *testing.T) {
	cs := pullSecretFixture()
	if err := setPullSecret(cs, "web", "regcred"); err != nil {
		t.Fatal(err)
	}
	if got := pullSecretsOn(t, cs); !reflect.DeepEqual(got, []string{"regcred"}) {
		t.Fatalf("imagePullSecrets = %v, want [regcred]", got)
	}
	patches := deploymentWrites(cs)
	if want := []string{`{"spec":{"template":{"spec":{"imagePullSecrets":[{"name":"regcred"}]}}}}`}; !reflect.DeepEqual(patches, want) {
		t.Fatalf("deployment writes = %v, want exactly %v", patches, want)
	}
	// Nothing else on the template moved.
	d, _ := cs.AppsV1().Deployments("shop").Get(context.Background(), "web", metav1.GetOptions{})
	if c := d.Spec.Template.Spec.Containers; len(c) != 1 || c[0].Image != "registry.example.com/private/web:1" {
		t.Fatalf("containers changed: %+v", c)
	}
}

func TestSetImagePullSecret_AddsAlongsideExistingEntries(t *testing.T) {
	cs := pullSecretFixture("old-one")
	if err := setPullSecret(cs, "web", "ghcr"); err != nil {
		t.Fatal(err)
	}
	got := pullSecretsOn(t, cs)
	if len(got) != 2 || !contains(got, "old-one") || !contains(got, "ghcr") {
		t.Fatalf("imagePullSecrets = %v, want old-one kept and ghcr added", got)
	}
}

func TestSetImagePullSecret_RefusesANameThatIsNotACandidate(t *testing.T) {
	cs := pullSecretFixture()
	err := setPullSecret(cs, "web", "made-up")
	if err == nil || !strings.Contains(err.Error(), "not one of the pull secrets") || !strings.Contains(err.Error(), "needs a human") {
		t.Fatalf("err = %v, want a refusal naming the candidate check", err)
	}
	if p := deploymentWrites(cs); len(p) != 0 {
		t.Fatalf("a refused name still wrote %v", p)
	}
}

func TestSetImagePullSecret_AlreadyPresentIsANoOp(t *testing.T) {
	cs := pullSecretFixture("regcred")
	if err := setPullSecret(cs, "web", "regcred"); err != nil {
		t.Fatalf("already present must succeed, got %v", err)
	}
	if p := deploymentWrites(cs); len(p) != 0 {
		t.Fatalf("an already-present name still wrote %v", p)
	}
}

func TestSetImagePullSecret_RefusesABadName(t *testing.T) {
	for _, bad := range []string{"", "Bad_Name", "-lead", strings.Repeat("a", 254), "a/b"} {
		cs := pullSecretFixture()
		if err := setPullSecret(cs, "web", bad); err == nil || !strings.Contains(err.Error(), "not a valid Secret name") {
			t.Errorf("name %q: err = %v, want a refusal", bad, err)
		}
		if len(cs.Actions()) != 0 {
			t.Errorf("name %q: a bad name still called the API: %v", bad, cs.Actions())
		}
	}
}

func TestSetImagePullSecret_MissingDeploymentIsAnError(t *testing.T) {
	cs := pullSecretFixture()
	if err := setPullSecret(cs, "gone", "regcred"); err == nil {
		t.Fatal("want an error for a missing Deployment")
	}
	if p := deploymentWrites(cs); len(p) != 0 {
		t.Fatalf("wrote %v", p)
	}
}

func TestSetImagePullSecret_NeverTouchesSecrets(t *testing.T) {
	cs := pullSecretFixture()
	if err := setPullSecret(cs, "web", "regcred"); err != nil {
		t.Fatal(err)
	}
	for _, a := range cs.Actions() {
		if a.GetResource().Resource == "secrets" {
			t.Fatalf("made a %s call on secrets", a.GetVerb())
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
