package signal

import "time"

type Source string

const (
	SourceK8sEvent Source = "k8s_event"
)

type Signal struct {
	Source    Source
	Type      string
	Severity  string
	Namespace string
	Kind      string
	Name      string
	Labels    map[string]string
	Timestamp time.Time
	Raw       string

	// GroupKey identifies the object's owning controller (e.g. a Deployment's
	// ReplicaSet), not the individual pod name — a crash-looping pod gets
	// deleted and recreated under a brand new name by its ReplicaSet each
	// time, so restart-limit counting (see reconcile.defaultMaxAuto and
	// policy.Policy.MaxAuto) has to key off something that stays stable across
	// those recreations. Falls back to Namespace+Kind+Name for objects with no
	// owner (bare pods).
	GroupKey string
}

// Label keys SAGE itself adds to Signal.Labels next to the pod's own labels.
// No pod carries them, so PodSelectorLabels drops them before Labels is used
// as a pod label selector (verify.CheckPodHealthy).
const (
	// LabelPullCause is set on ImagePullError signals: "auth", "not_found"
	// or "unknown" (see k8swatch.ImagePullCause).
	LabelPullCause = "pull_cause"
	// LabelJobName and LabelCronJobName are set on JobFailed signals: the
	// failed Job, and the CronJob that owns it when there is one.
	LabelJobName     = "job_name"
	LabelCronJobName = "cronjob_name"
)

var derivedLabels = map[string]bool{LabelPullCause: true, LabelJobName: true, LabelCronJobName: true}

// PodSelectorLabels returns a copy of labels without the SAGE-derived keys.
func PodSelectorLabels(labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		if !derivedLabels[k] {
			out[k] = v
		}
	}
	return out
}
