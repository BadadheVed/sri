package verify_test

import (
	"context"
	"errors"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/verify"
)

func cronJob(suspend *bool) *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "default"},
		Spec:       batchv1.CronJobSpec{Schedule: "0 2 * * *", Suspend: suspend},
	}
}

func TestCheckCronJobSuspended_ReadsBackSpecSuspend(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		suspend *bool
		want    bool
	}{"suspended": {&yes, true}, "not suspended": {&no, false}, "unset": {nil, false}} {
		t.Run(name, func(t *testing.T) {
			got, err := verify.CheckCronJobSuspended(context.Background(), fake.NewSimpleClientset(cronJob(c.suspend)), "default", "nightly")
			if err != nil || got != c.want {
				t.Fatalf("CheckCronJobSuspended = %v, %v; want %v, nil", got, err, c.want)
			}
		})
	}
}

func TestCheckCronJobSuspended_AReadFailureIsAnError(t *testing.T) {
	if _, err := verify.CheckCronJobSuspended(context.Background(), fake.NewSimpleClientset(), "default", "nightly"); err == nil {
		t.Fatal("a missing CronJob must be an error, not 'not suspended'")
	}
	clientset := fake.NewSimpleClientset(cronJob(nil))
	clientset.PrependReactor("get", "cronjobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	if _, err := verify.CheckCronJobSuspended(context.Background(), clientset, "default", "nightly"); err == nil {
		t.Fatal("a failed read must be an error")
	}
	if _, err := verify.CheckCronJobSuspended(context.Background(), fake.NewSimpleClientset(), "default", ""); err == nil {
		t.Fatal("no name must be an error")
	}
}
