package execute_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/execute"
)

const cronUID = types.UID("cron-uid-1")

func nightlyCronJob(suspended bool) *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "default", UID: cronUID},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 2 * * *", Suspend: &suspended,
			ConcurrencyPolicy: batchv1.ForbidConcurrent,
		},
	}
}

// cronJobRun is a Job owned by the "nightly" CronJob, created minutesAgo
// minutes ago, with the Failed (or Complete) condition set.
func cronJobRun(name string, minutesAgo int, failed bool) *batchv1.Job {
	cond := batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}
	if failed {
		cond = batchv1.JobCondition{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "Job has reached the specified backoff limit"}
	}
	isController := true
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "default",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Duration(minutesAgo) * time.Minute)),
			OwnerReferences:   []metav1.OwnerReference{{Kind: "CronJob", Name: "nightly", UID: cronUID, Controller: &isController}},
		},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{cond}},
	}
}

func cronJobPatches(clientset *fake.Clientset) []string {
	var out []string
	for _, a := range clientset.Actions() {
		if a.GetResource().Resource != "cronjobs" {
			continue
		}
		if p, ok := a.(k8stesting.PatchAction); ok {
			out = append(out, string(p.GetPatch()))
		}
		if a.GetVerb() == "update" || a.GetVerb() == "delete" || a.GetVerb() == "create" {
			out = append(out, a.GetVerb())
		}
	}
	return out
}

func isSuspended(t *testing.T, clientset *fake.Clientset) bool {
	t.Helper()
	cj, err := clientset.BatchV1().CronJobs("default").Get(context.Background(), "nightly", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return cj.Spec.Suspend != nil && *cj.Spec.Suspend
}

func suspend(t *testing.T, clientset *fake.Clientset, jobName string) (string, error) {
	t.Helper()
	return execute.NewExecutor(clientset).SuspendCronJob(context.Background(), "default", jobName)
}

func TestSuspendCronJob_ThreeFailedRunsSuspendsIt(t *testing.T) {
	cj := nightlyCronJob(false)
	clientset := fake.NewSimpleClientset(cj,
		cronJobRun("nightly-3", 10, true), cronJobRun("nightly-2", 70, true), cronJobRun("nightly-1", 130, true))

	name, err := suspend(t, clientset, "nightly-3")
	if err != nil {
		t.Fatalf("SuspendCronJob: %v", err)
	}
	if name != "nightly" {
		t.Errorf("cronjob name = %q, want nightly", name)
	}
	if !isSuspended(t, clientset) {
		t.Fatal("the CronJob must be suspended")
	}
	patches := cronJobPatches(clientset)
	if len(patches) != 1 || patches[0] != `{"spec":{"suspend":true}}` {
		t.Fatalf("want exactly one patch of spec.suspend only, got %v", patches)
	}
	after, _ := clientset.BatchV1().CronJobs("default").Get(context.Background(), "nightly", metav1.GetOptions{})
	if after.Spec.Schedule != "0 2 * * *" || after.Spec.ConcurrencyPolicy != batchv1.ForbidConcurrent {
		t.Errorf("no other field may change: %+v", after.Spec)
	}
}

// Only the 3 newest runs count: an older success does not block it.
func TestSuspendCronJob_OnlyTheThreeNewestRunsCount(t *testing.T) {
	clientset := fake.NewSimpleClientset(nightlyCronJob(false),
		cronJobRun("nightly-4", 5, true), cronJobRun("nightly-3", 65, true), cronJobRun("nightly-2", 125, true),
		cronJobRun("nightly-1", 185, false))
	if _, err := suspend(t, clientset, "nightly-4"); err != nil {
		t.Fatalf("SuspendCronJob: %v", err)
	}
	if !isSuspended(t, clientset) {
		t.Fatal("the CronJob must be suspended")
	}
}

func TestSuspendCronJob_RefusesWhenOneOfTheLastThreeSucceeded(t *testing.T) {
	clientset := fake.NewSimpleClientset(nightlyCronJob(false),
		cronJobRun("nightly-3", 10, true), cronJobRun("nightly-2", 70, false), cronJobRun("nightly-1", 130, true))

	_, err := suspend(t, clientset, "nightly-3")
	if err == nil {
		t.Fatal("must refuse when the last 3 Jobs did not all fail")
	}
	if !strings.Contains(err.Error(), "3 Jobs") || !strings.Contains(err.Error(), "2 failed") {
		t.Errorf("the refusal must say how many Jobs were found and how many failed, got: %v", err)
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("a refusal must not patch, got %v", p)
	}
	if isSuspended(t, clientset) {
		t.Fatal("the CronJob must not be suspended")
	}
}

func TestSuspendCronJob_RefusesWithFewerThanThreeJobs(t *testing.T) {
	clientset := fake.NewSimpleClientset(nightlyCronJob(false),
		cronJobRun("nightly-2", 10, true), cronJobRun("nightly-1", 70, true))

	_, err := suspend(t, clientset, "nightly-2")
	if err == nil {
		t.Fatal("must refuse with fewer than 3 Jobs")
	}
	if !strings.Contains(err.Error(), "2 Jobs") || !strings.Contains(err.Error(), "2 failed") {
		t.Errorf("the refusal must say how many Jobs were found and how many failed, got: %v", err)
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("a refusal must not patch, got %v", p)
	}
}

// Jobs of another CronJob, or of an older CronJob with the same name, are not
// counted.
func TestSuspendCronJob_CountsOnlyJobsOwnedByThisCronJob(t *testing.T) {
	other := cronJobRun("other-1", 20, true)
	other.OwnerReferences[0].Name, other.OwnerReferences[0].UID = "other", "other-uid"
	stale := cronJobRun("nightly-old", 30, true)
	stale.OwnerReferences[0].UID = "an-older-nightly"
	bare := cronJobRun("manual", 40, true)
	bare.OwnerReferences = nil
	clientset := fake.NewSimpleClientset(nightlyCronJob(false),
		cronJobRun("nightly-2", 10, true), cronJobRun("nightly-1", 70, true), other, stale, bare)

	if _, err := suspend(t, clientset, "nightly-2"); err == nil || !strings.Contains(err.Error(), "2 Jobs") {
		t.Fatalf("only the CronJob's own Jobs count, want a refusal naming 2 Jobs, got: %v", err)
	}
	if isSuspended(t, clientset) {
		t.Fatal("the CronJob must not be suspended")
	}
}

func TestSuspendCronJob_AlreadySuspendedIsANoOp(t *testing.T) {
	clientset := fake.NewSimpleClientset(nightlyCronJob(true),
		cronJobRun("nightly-3", 10, true), cronJobRun("nightly-2", 70, true), cronJobRun("nightly-1", 130, true))

	name, err := suspend(t, clientset, "nightly-3")
	if err != nil {
		t.Fatalf("already suspended must succeed, got: %v", err)
	}
	if name != "nightly" {
		t.Errorf("cronjob name = %q, want nightly", name)
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("already suspended must not patch, got %v", p)
	}
}

func TestSuspendCronJob_RefusesAJobWithNoCronJobOwner(t *testing.T) {
	bare := cronJobRun("manual", 10, true)
	bare.OwnerReferences = nil
	clientset := fake.NewSimpleClientset(bare)

	_, err := suspend(t, clientset, "manual")
	if err == nil || !strings.Contains(err.Error(), "not owned by a CronJob") {
		t.Fatalf("a bare Job must be refused with a clear message, got: %v", err)
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("a refusal must not patch, got %v", p)
	}
}

func TestSuspendCronJob_CronJobGoneIsAnError(t *testing.T) {
	clientset := fake.NewSimpleClientset(cronJobRun("nightly-1", 10, true))

	_, err := suspend(t, clientset, "nightly-1")
	if err == nil || !strings.Contains(err.Error(), "nightly") {
		t.Fatalf("a missing CronJob must be an error naming it, got: %v", err)
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("must not patch, got %v", p)
	}
}

func TestSuspendCronJob_JobGoneIsAnError(t *testing.T) {
	clientset := fake.NewSimpleClientset(nightlyCronJob(false))
	if _, err := suspend(t, clientset, "nightly-9"); err == nil {
		t.Fatal("a Job that cannot be read must be an error")
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("must not patch, got %v", p)
	}
}

func TestSuspendCronJob_SurfacesAPatchFailure(t *testing.T) {
	clientset := fake.NewSimpleClientset(nightlyCronJob(false),
		cronJobRun("nightly-3", 10, true), cronJobRun("nightly-2", 70, true), cronJobRun("nightly-1", 130, true))
	clientset.PrependReactor("patch", "cronjobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	name, err := suspend(t, clientset, "nightly-3")
	if err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("want the patch error to surface, got: %v", err)
	}
	if name != "nightly" {
		t.Errorf("cronjob name = %q, want nightly even on failure", name)
	}
}

func TestSuspendCronJob_RejectsEmptyInput(t *testing.T) {
	clientset := fake.NewSimpleClientset()
	for _, in := range [][2]string{{"", "job"}, {"default", ""}} {
		if _, err := execute.NewExecutor(clientset).SuspendCronJob(context.Background(), in[0], in[1]); err == nil {
			t.Errorf("SuspendCronJob(%q, %q) must be refused", in[0], in[1])
		}
	}
	if n := len(clientset.Actions()); n != 0 {
		t.Errorf("bad input must not touch the cluster, got %d calls", n)
	}
}

// A run that succeeded after the failures and was then pruned (success history
// 0, or a TTL) is still on the CronJob's own record: the CronJob has recovered,
// so it is not suspended.
func TestSuspendCronJob_RefusesWhenTheCronJobSucceededAfterTheFailures(t *testing.T) {
	cj := nightlyCronJob(false)
	after := metav1.NewTime(time.Now().Add(-100 * time.Minute)) // after the oldest failure (130 min ago)
	cj.Status.LastSuccessfulTime = &after
	clientset := fake.NewSimpleClientset(cj,
		cronJobRun("nightly-3", 10, true), cronJobRun("nightly-2", 70, true), cronJobRun("nightly-1", 130, true))

	_, err := suspend(t, clientset, "nightly-3")
	if err == nil || !strings.Contains(err.Error(), "succeeded at") || !strings.Contains(err.Error(), "after") {
		t.Fatalf("want a refusal saying a run succeeded after the failures, got: %v", err)
	}
	if p := cronJobPatches(clientset); len(p) != 0 {
		t.Fatalf("a refusal must not patch, got %v", p)
	}
}

func TestSuspendCronJob_ASuccessBeforeTheFailuresDoesNotBlockIt(t *testing.T) {
	cj := nightlyCronJob(false)
	before := metav1.NewTime(time.Now().Add(-200 * time.Minute))
	cj.Status.LastSuccessfulTime = &before
	clientset := fake.NewSimpleClientset(cj,
		cronJobRun("nightly-3", 10, true), cronJobRun("nightly-2", 70, true), cronJobRun("nightly-1", 130, true))
	if _, err := suspend(t, clientset, "nightly-3"); err != nil {
		t.Fatalf("SuspendCronJob: %v", err)
	}
	if !isSuspended(t, clientset) {
		t.Fatal("the CronJob must be suspended")
	}
}

// A Failed condition that is not True does not count as a failure.
func TestSuspendCronJob_AFailedConditionThatIsNotTrueIsNotAFailure(t *testing.T) {
	for _, status := range []corev1.ConditionStatus{corev1.ConditionFalse, corev1.ConditionUnknown} {
		newest := cronJobRun("nightly-3", 10, true)
		newest.Status.Conditions[0].Status = status
		clientset := fake.NewSimpleClientset(nightlyCronJob(false),
			newest, cronJobRun("nightly-2", 70, true), cronJobRun("nightly-1", 130, true))
		if _, err := suspend(t, clientset, "nightly-3"); err == nil || !strings.Contains(err.Error(), "2 failed") {
			t.Fatalf("Failed=%s must not count, want a refusal naming 2 failed, got: %v", status, err)
		}
		if p := cronJobPatches(clientset); len(p) != 0 {
			t.Fatalf("a refusal must not patch, got %v", p)
		}
	}
}

// Jobs created in the same second are ordered by name, descending (the
// CronJob controller's names grow with the scheduled time), so the newest 3
// are always the same 3 whatever order the API lists them in.
func TestSuspendCronJob_SameSecondJobsAreOrderedByNameDescending(t *testing.T) {
	same := func(name string, failed bool) *batchv1.Job {
		j := cronJobRun(name, 0, failed)
		j.CreationTimestamp = metav1.NewTime(time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC))
		return j
	}
	// The 3 highest names failed; "nightly-a" (lowest) succeeded and must not count.
	for i := 0; i < 5; i++ {
		clientset := fake.NewSimpleClientset(nightlyCronJob(false),
			same("nightly-a", false), same("nightly-d", true), same("nightly-b", true), same("nightly-c", true))
		if _, err := suspend(t, clientset, "nightly-d"); err != nil {
			t.Fatalf("run %d: the 3 highest names all failed, want suspended, got: %v", i, err)
		}
	}
	clientset := fake.NewSimpleClientset(nightlyCronJob(false),
		same("nightly-z", false), same("nightly-d", true), same("nightly-b", true), same("nightly-c", true))
	if _, err := suspend(t, clientset, "nightly-d"); err == nil {
		t.Fatal("nightly-z is the newest by the tie-break and succeeded, want a refusal")
	}
}
