package verify_test

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/verify"
)

func podWithUID(uid string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "shop", UID: types.UID(uid)}}
}

func TestCheckPodGone(t *testing.T) {
	cases := map[string]struct {
		objs []runtime.Object
		want bool
	}{
		"not found":                     {nil, true},
		"a different pod took the name": {[]runtime.Object{podWithUID("new")}, true},
		"the same pod is still there":   {[]runtime.Object{podWithUID("old")}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := verify.CheckPodGone(context.Background(), fake.NewSimpleClientset(c.objs...), "shop", "web-1", "old", 30*time.Millisecond, 5*time.Millisecond)
			if err != nil || got != c.want {
				t.Fatalf("CheckPodGone = %v, %v; want %v, nil", got, err, c.want)
			}
		})
	}
}

// Deletion can take a moment: the pod is still there on the first read and gone
// on a later one.
func TestCheckPodGone_WaitsForTheDeletionToFinish(t *testing.T) {
	cs := fake.NewSimpleClientset(podWithUID("old"))
	go func() {
		time.Sleep(20 * time.Millisecond)
		_ = cs.CoreV1().Pods("shop").Delete(context.Background(), "web-1", metav1.DeleteOptions{})
	}()
	got, err := verify.CheckPodGone(context.Background(), cs, "shop", "web-1", "old", 2*time.Second, 5*time.Millisecond)
	if err != nil || !got {
		t.Fatalf("CheckPodGone = %v, %v; want true, nil", got, err)
	}
}

// Not being able to look is an error, never "gone".
func TestCheckPodGone_AReadFailureAndMissingInputAreErrors(t *testing.T) {
	cs := fake.NewSimpleClientset(podWithUID("old"))
	cs.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("api down")
	})
	if got, err := verify.CheckPodGone(context.Background(), cs, "shop", "web-1", "old", 20*time.Millisecond, 5*time.Millisecond); err == nil || got {
		t.Fatalf("a failed read must be an error, got %v, %v", got, err)
	}
	for _, in := range [][3]string{{"", "web-1", "old"}, {"shop", "", "old"}, {"shop", "web-1", ""}} {
		if got, err := verify.CheckPodGone(context.Background(), fake.NewSimpleClientset(), in[0], in[1], in[2], time.Millisecond, time.Millisecond); err == nil || got {
			t.Errorf("CheckPodGone(%q,%q,%q) = %v, %v; want an error", in[0], in[1], in[2], got, err)
		}
	}
}
