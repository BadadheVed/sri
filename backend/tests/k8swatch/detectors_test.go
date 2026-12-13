package k8swatch_test

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/k8swatch"
	"sre-platform/backend/internal/signal"
)

func collect(objects ...runtime.Object) (*k8swatch.Watcher, *[]signal.Signal) {
	var got []signal.Signal
	w := k8swatch.NewWatcher(fake.NewSimpleClientset(objects...), func(s signal.Signal) { got = append(got, s) }, "")
	return w, &got
}

func event(kind, namespace, name, reason, message string) *corev1.Event {
	return &corev1.Event{
		InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: namespace, Name: name},
		Reason:         reason,
		Message:        message,
		LastTimestamp:  metav1.NewTime(time.Now()),
	}
}

func TestWatcher_JobBackoffLimitExceeded(t *testing.T) {
	cronOwned := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "nightly-29012345", Namespace: "batch",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly", UID: "cj-1"}},
	}}
	bare := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migrate-1", Namespace: "batch"}}

	tests := []struct {
		name         string
		jobName      string
		wantGroupKey string
		wantLabels   map[string]string
	}{
		{
			name: "cronjob-owned job groups on the cronjob", jobName: "nightly-29012345",
			wantGroupKey: "batch/CronJob/nightly",
			wantLabels:   map[string]string{signal.LabelJobName: "nightly-29012345", signal.LabelCronJobName: "nightly"},
		},
		{
			name: "bare job groups on itself", jobName: "migrate-1",
			wantGroupKey: "batch/Job/migrate-1",
			wantLabels:   map[string]string{signal.LabelJobName: "migrate-1"},
		},
		{
			// The Job was deleted (ttlSecondsAfterFinished) before the event
			// arrived: still a signal, grouped on the Job name.
			name: "unreadable job still emits, grouped on itself", jobName: "gone-1",
			wantGroupKey: "batch/Job/gone-1",
			wantLabels:   map[string]string{signal.LabelJobName: "gone-1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, got := collect(cronOwned, bare)
			w.HandleAddEvent(event("Job", "batch", tc.jobName, "BackoffLimitExceeded", "Job has reached the specified backoff limit"))

			if len(*got) != 1 {
				t.Fatalf("expected 1 signal, got %+v", *got)
			}
			s := (*got)[0]
			if s.Type != "JobFailed" || s.Kind != "Job" || s.Name != tc.jobName || s.Namespace != "batch" {
				t.Errorf("unexpected signal identity: %+v", s)
			}
			if s.GroupKey != tc.wantGroupKey {
				t.Errorf("group key: want %q, got %q", tc.wantGroupKey, s.GroupKey)
			}
			if len(s.Labels) != len(tc.wantLabels) {
				t.Errorf("labels: want %v, got %v", tc.wantLabels, s.Labels)
			}
			for k, v := range tc.wantLabels {
				if s.Labels[k] != v {
					t.Errorf("label %s: want %q, got %q (all: %v)", k, v, s.Labels[k], s.Labels)
				}
			}
			if s.Raw != "Job has reached the specified backoff limit" {
				t.Errorf("raw: got %q", s.Raw)
			}
		})
	}
}

func TestWatcher_DropsWhatItShould(t *testing.T) {
	tests := []struct {
		name string
		ev   *corev1.Event
	}{
		{"unknown job reason", event("Job", "batch", "j-1", "SuccessfulCreate", "Created pod: j-1-abcde")},
		{"job deadline exceeded is not in scope", event("Job", "batch", "j-1", "DeadlineExceeded", "Job was active longer than specified deadline")},
		{"BackoffLimitExceeded on a non-Job kind", event("Pod", "default", "web-1", "BackoffLimitExceeded", "x")},
		{"pod reason on a Job kind", event("Job", "batch", "j-1", "Unhealthy", "Readiness probe failed")},
		{"non-Pod non-Job kind", event("Deployment", "default", "web", "Evicted", "The node was low on resource: memory.")},
		{"evicted on a node", event("Node", "", "node-1", "Evicted", "x")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, got := collect()
			w.HandleAddEvent(tc.ev)
			if len(*got) != 0 {
				t.Errorf("expected no signal, got %+v", *got)
			}
		})
	}
}

func TestWatcher_JobInSelfNamespaceIsDropped(t *testing.T) {
	var got []signal.Signal
	w := k8swatch.NewWatcher(fake.NewSimpleClientset(), func(s signal.Signal) { got = append(got, s) }, "sage")
	w.HandleAddEvent(event("Job", "sage", "sage-migrate-1", "BackoffLimitExceeded", "Job has reached the specified backoff limit"))
	if len(got) != 0 {
		t.Errorf("expected no signal for a Job in the watcher's own namespace, got %+v", got)
	}
}

func TestWatcher_PodEvicted(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc-xyz", Namespace: "default",
		Labels:          map[string]string{"app": "web"},
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc"}},
	}}
	w, got := collect(pod)
	msg := "The node was low on resource: memory. Threshold quantity: 100Mi, available: 51200Ki. Container app was using 812Mi, request is 256Mi, has larger consumption of memory."
	w.HandleAddEvent(event("Pod", "default", "web-abc-xyz", "Evicted", msg))

	if len(*got) != 1 {
		t.Fatalf("expected 1 signal, got %+v", *got)
	}
	s := (*got)[0]
	if s.Type != "PodEvicted" || s.Kind != "Pod" || s.Raw != msg {
		t.Errorf("unexpected signal: %+v", s)
	}
	if s.GroupKey != "default/ReplicaSet/web-abc" {
		t.Errorf("expected owner group key, got %q", s.GroupKey)
	}
	if s.Labels["app"] != "web" {
		t.Errorf("expected pod labels, got %v", s.Labels)
	}
	if _, ok := s.Labels[signal.LabelPullCause]; ok {
		t.Errorf("an eviction must not carry pull_cause, got %v", s.Labels)
	}
}

func TestWatcher_ImagePullSignalsCarryPullCause(t *testing.T) {
	tests := []struct {
		name, reason, message, want string
	}{
		{"auth", "Failed", `Failed to pull image "registry.example.com/team/app:1.2": rpc error: code = Unknown desc = failed to pull and unpack image "registry.example.com/team/app:1.2": failed to resolve reference "registry.example.com/team/app:1.2": pull access denied, repository does not exist or may require authorization: server message: insufficient_scope: authorization failed`, "auth"},
		{"not found", "Failed", `Failed to pull image "registry.example.com/team/app:9.9": rpc error: code = NotFound desc = failed to pull and unpack image "registry.example.com/team/app:9.9": failed to resolve reference "registry.example.com/team/app:9.9": registry.example.com/team/app:9.9: not found`, "not_found"},
		{"unknown", "Failed", `Failed to pull image "registry.example.com/team/app:1.2": rpc error: code = Unknown desc = failed to pull and unpack image "registry.example.com/team/app:1.2": failed to resolve reference "registry.example.com/team/app:1.2": failed to do request: Head "https://registry.example.com/v2/team/app/manifests/1.2": dial tcp: lookup registry.example.com: no such host`, "unknown"},
		{"back-off pulling has no cause", "BackOff", `Back-off pulling image "registry.example.com/team/app:1.2"`, "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "default", Labels: map[string]string{"app": "web"}}}
			w, got := collect(pod)
			w.HandleAddEvent(event("Pod", "default", "web-1", tc.reason, tc.message))

			if len(*got) != 1 || (*got)[0].Type != "ImagePullError" {
				t.Fatalf("expected 1 ImagePullError signal, got %+v", *got)
			}
			labels := (*got)[0].Labels
			if labels[signal.LabelPullCause] != tc.want {
				t.Errorf("pull_cause: want %q, got %q", tc.want, labels[signal.LabelPullCause])
			}
			if labels["app"] != "web" {
				t.Errorf("pod labels lost: %v", labels)
			}
		})
	}
}

func TestWatcher_PullCauseWithoutPodStillLabelled(t *testing.T) {
	w, got := collect()
	w.HandleAddEvent(event("Pod", "default", "web-1", "Failed", `Failed to pull image "x:1": rpc error: code = Unknown desc = unauthorized: authentication required`))
	if len(*got) != 1 || (*got)[0].Labels[signal.LabelPullCause] != "auth" {
		t.Fatalf("expected pull_cause=auth even when the pod Get fails, got %+v", *got)
	}
}

func TestWatcher_CrashLoopHasNoPullCause(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "default", Labels: map[string]string{"app": "web"}}}
	w, got := collect(pod)
	w.HandleAddEvent(event("Pod", "default", "web-1", "BackOff", "Back-off restarting failed container app in pod web-1_default"))
	if len(*got) != 1 {
		t.Fatalf("expected 1 signal, got %+v", *got)
	}
	if _, ok := (*got)[0].Labels[signal.LabelPullCause]; ok {
		t.Errorf("crash loop must not carry pull_cause: %v", (*got)[0].Labels)
	}
}

func TestImagePullCause(t *testing.T) {
	tests := []struct {
		name, message, want string
	}{
		{
			// Contains "does not exist" (not_found) AND "pull access denied"
			// (auth): auth wins, because Docker Hub answers this way for a
			// private repo it will not reveal, and the fix is credentials.
			"docker hub private repo, auth wins over does-not-exist",
			`Failed to pull image "registry.example.com/team/app:1.2": rpc error: code = Unknown desc = failed to pull and unpack image "registry.example.com/team/app:1.2": failed to resolve reference "registry.example.com/team/app:1.2": pull access denied, repository does not exist or may require authorization: server message: insufficient_scope: authorization failed`,
			"auth",
		},
		{
			"manifest unknown",
			`Failed to pull image "registry.example.com/team/app:9.9": rpc error: code = NotFound desc = failed to pull and unpack image "registry.example.com/team/app:9.9": failed to resolve reference "registry.example.com/team/app:9.9": manifest for app:9.9 not found: manifest unknown: manifest unknown`,
			"not_found",
		},
		{
			"containerd tag not found",
			`Failed to pull image "nginx:doesnotexist": rpc error: code = NotFound desc = failed to pull and unpack image "docker.io/library/nginx:doesnotexist": failed to resolve reference "docker.io/library/nginx:doesnotexist": docker.io/library/nginx:doesnotexist: not found`,
			"not_found",
		},
		{
			"registry name unknown",
			`Failed to pull image "registry.example.com/nope/app:1.0": rpc error: code = Unknown desc = Error response from daemon: name unknown: repository name not known to registry`,
			"not_found",
		},
		{
			"401 unauthorized from a private registry",
			`Failed to pull image "123456789012.dkr.ecr.us-east-1.amazonaws.com/app:1.0": rpc error: code = Unknown desc = failed to pull and unpack image "123456789012.dkr.ecr.us-east-1.amazonaws.com/app:1.0": failed to resolve reference "123456789012.dkr.ecr.us-east-1.amazonaws.com/app:1.0": unexpected status from HEAD request to https://123456789012.dkr.ecr.us-east-1.amazonaws.com/v2/app/manifests/1.0: 401 Unauthorized`,
			"auth",
		},
		{
			"ghcr anonymous token refused with 401",
			`Failed to pull image "ghcr.io/acme/app:2.0": rpc error: code = Unknown desc = failed to pull and unpack image "ghcr.io/acme/app:2.0": failed to resolve reference "ghcr.io/acme/app:2.0": failed to authorize: failed to fetch anonymous token: unexpected status: 401 Unauthorized`,
			"auth",
		},
		{
			"requested access is denied",
			`Failed to pull image "acme/private:1.0": rpc error: code = Unknown desc = Error response from daemon: pull access denied for acme/private, repository does not exist or may require 'docker login': denied: requested access to the resource is denied`,
			"auth",
		},
		{
			"403 forbidden from artifact registry",
			`Failed to pull image "europe-docker.pkg.dev/proj/repo/app:1": rpc error: code = Unknown desc = failed to pull and unpack image "europe-docker.pkg.dev/proj/repo/app:1": failed to resolve reference "europe-docker.pkg.dev/proj/repo/app:1": failed to authorize: failed to fetch oauth token: unexpected status from GET request to https://europe-docker.pkg.dev/v2/token?scope=repository%3Aproj%2Frepo%2Fapp%3Apull&service=europe-docker.pkg.dev: 403 Forbidden`,
			"auth",
		},
		{
			"case insensitive",
			`FAILED TO PULL IMAGE "X:1": MANIFEST UNKNOWN`,
			"not_found",
		},
		{
			"dns failure is unknown",
			`Failed to pull image "registry.example.com/team/app:1.2": rpc error: code = Unknown desc = failed to pull and unpack image "registry.example.com/team/app:1.2": failed to resolve reference "registry.example.com/team/app:1.2": failed to do request: Head "https://registry.example.com/v2/team/app/manifests/1.2": dial tcp: lookup registry.example.com: no such host`,
			"unknown",
		},
		{
			"rate limit is unknown",
			`Failed to pull image "nginx:1.25": rpc error: code = Unknown desc = failed to pull and unpack image "docker.io/library/nginx:1.25": failed to copy: httpReadSeeker: failed open: unexpected status code https://registry-1.docker.io/v2/library/nginx/manifests/sha256:abc: 429 Too Many Requests - Server message: toomanyrequests: You have reached your pull rate limit.`,
			"unknown",
		},
		{
			// Node-side: the image was found and fetched, unpacking it failed.
			// "permission denied" here is the node's filesystem, not the registry.
			"node-side permission denied is unknown",
			`Failed to pull image "registry.example.com/team/app:1.2": rpc error: code = Unknown desc = failed to pull and unpack image "registry.example.com/team/app:1.2": failed to extract layer sha256:abc: mkdir /var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/42/fs: permission denied: unknown`,
			"unknown",
		},
		{
			"ecr without credentials",
			`Failed to pull image "123456789012.dkr.ecr.us-east-1.amazonaws.com/app:1.0": rpc error: code = Unknown desc = Error response from daemon: Get "https://123456789012.dkr.ecr.us-east-1.amazonaws.com/v2/app/manifests/1.0": no basic auth credentials`,
			"auth",
		},
		{
			"registry access denied",
			`Failed to pull image "myregistry.azurecr.io/app:1.0": rpc error: code = Unknown desc = failed to pull and unpack image "myregistry.azurecr.io/app:1.0": failed to resolve reference "myregistry.azurecr.io/app:1.0": unexpected status: 403: access denied`,
			"auth",
		},
		{"back-off message is unknown", `Back-off pulling image "registry.example.com/team/app:1.2"`, "unknown"},
		{"empty", "", "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := k8swatch.ImagePullCause(tc.message); got != tc.want {
				t.Errorf("ImagePullCause: want %q, got %q", tc.want, got)
			}
		})
	}
}
