package introspect_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/introspect"
)

const reportUID = types.UID("report-uid")

func reportCronJob() *batchv1.CronJob {
	suspended := true
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "report", Namespace: "batch", UID: reportUID},
		Spec: batchv1.CronJobSpec{
			Schedule: "*/15 * * * *", Suspend: &suspended, ConcurrencyPolicy: batchv1.ReplaceConcurrent,
		},
	}
}

// reportRun is a Job of the "report" CronJob created i hours ago.
// state is "failed", "succeeded" or "active".
func reportRun(i int, state, message string) *batchv1.Job {
	created := time.Now().Add(-time.Duration(i) * time.Hour)
	start := metav1.NewTime(created.Add(time.Second))
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("report-%d", i), Namespace: "batch", CreationTimestamp: metav1.NewTime(created),
			OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "report", UID: reportUID}},
		},
		Status: batchv1.JobStatus{StartTime: &start},
	}
	switch state {
	case "failed":
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: message}}
	case "succeeded":
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	case "active":
		job.Status.Active = 1
	}
	return job
}

func TestDescribeCronJob_ByCronJobName(t *testing.T) {
	clientset := fake.NewSimpleClientset(reportCronJob(),
		reportRun(0, "active", ""), reportRun(1, "failed", "pull access denied"), reportRun(2, "succeeded", ""))

	s, err := introspect.DescribeCronJob(context.Background(), clientset, "batch", "report")
	if err != nil {
		t.Fatalf("DescribeCronJob: %v", err)
	}
	if s.CronJobName != "report" || s.Schedule != "*/15 * * * *" || !s.Suspended || s.ConcurrencyPolicy != "Replace" {
		t.Errorf("summary = %+v", s)
	}
	if s.JobsFound != 3 || len(s.RecentJobs) != 3 {
		t.Fatalf("jobs = %d found, %d returned, want 3 and 3", s.JobsFound, len(s.RecentJobs))
	}
	want := []struct{ name, status string }{{"report-0", "active"}, {"report-1", "failed"}, {"report-2", "succeeded"}}
	for i, w := range want {
		if got := s.RecentJobs[i]; got.Name != w.name || got.Status != w.status || got.StartTime == "" {
			t.Errorf("job %d = %+v, want %s %s with a start time (newest first)", i, got, w.name, w.status)
		}
	}
	if f := s.RecentJobs[1]; f.FailureReason != "BackoffLimitExceeded" || f.FailureMessage != "pull access denied" {
		t.Errorf("failed job = %+v, want the Failed condition's reason and message", f)
	}
	if s.RecentJobs[2].FailureReason != "" || s.RecentJobs[2].FailureMessage != "" {
		t.Errorf("a succeeded job has no failure: %+v", s.RecentJobs[2])
	}
}

// The incident carries the Job's name: it resolves to the owning CronJob.
func TestDescribeCronJob_ByJobName(t *testing.T) {
	clientset := fake.NewSimpleClientset(reportCronJob(), reportRun(0, "failed", "boom"))
	s, err := introspect.DescribeCronJob(context.Background(), clientset, "batch", "report-0")
	if err != nil {
		t.Fatalf("DescribeCronJob: %v", err)
	}
	if s.CronJobName != "report" || len(s.RecentJobs) != 1 {
		t.Errorf("summary = %+v, want the report CronJob with one Job", s)
	}
}

func TestDescribeCronJob_KeepsTheNewestFiveAndCutsLongMessages(t *testing.T) {
	objs := []runtime.Object{reportCronJob()}
	long := strings.Repeat("é", 900)
	for i := 0; i < 8; i++ {
		objs = append(objs, reportRun(i, "failed", long))
	}
	s, err := introspect.DescribeCronJob(context.Background(), fake.NewSimpleClientset(objs...), "batch", "report")
	if err != nil {
		t.Fatalf("DescribeCronJob: %v", err)
	}
	if s.JobsFound != 8 || len(s.RecentJobs) != 5 {
		t.Fatalf("jobs = %d found, %d returned, want 8 and 5", s.JobsFound, len(s.RecentJobs))
	}
	for i, j := range s.RecentJobs {
		if j.Name != fmt.Sprintf("report-%d", i) {
			t.Errorf("job %d = %s, want newest first", i, j.Name)
		}
		if n := utf8.RuneCountInString(j.FailureMessage); n > 500 || !utf8.ValidString(j.FailureMessage) {
			t.Errorf("message has %d runes (valid UTF-8: %v), want at most 500", n, utf8.ValidString(j.FailureMessage))
		}
	}
}

func TestDescribeCronJob_JobWithoutACronJobIsAnError(t *testing.T) {
	bare := reportRun(0, "failed", "x")
	bare.OwnerReferences = nil
	_, err := introspect.DescribeCronJob(context.Background(), fake.NewSimpleClientset(bare), "batch", "report-0")
	if err == nil || !strings.Contains(err.Error(), "not owned by a CronJob") {
		t.Fatalf("want a clear error for a bare Job, got: %v", err)
	}
}

func TestDescribeCronJob_NothingByThatNameIsAnError(t *testing.T) {
	if _, err := introspect.DescribeCronJob(context.Background(), fake.NewSimpleClientset(), "batch", "missing"); err == nil {
		t.Fatal("want an error when neither a CronJob nor a Job has that name")
	}
}

// The tool only reads.
func TestDescribeCronJob_OnlyReads(t *testing.T) {
	clientset := fake.NewSimpleClientset(reportCronJob(), reportRun(0, "failed", "x"))
	if _, err := introspect.DescribeCronJob(context.Background(), clientset, "batch", "report-0"); err != nil {
		t.Fatal(err)
	}
	for _, a := range clientset.Actions() {
		if v := a.GetVerb(); v != "get" && v != "list" {
			t.Errorf("describe_cronjob made a %s call", v)
		}
	}
}
