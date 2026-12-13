// This package is read-only by construction — it has no method that calls
// Delete/Update/Patch/Create on anything. mcp-readonly-server (cmd/mcp-readonly-server)
// only ever exposes functions defined here as MCP tools, so this file is
// the actual enforcement point for "ai/ never mutates the cluster": there
// is simply nothing to call that would.
package introspect

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/k8sresolve"
)

// Bounds on what the log and event tools hand to the model. They are the
// ceiling on context (and so on spend) per tool call; the model's own
// tail_lines request can only go lower.
const (
	defaultLogLines = 50
	maxLogLines     = 100
	// maxLogBytes only bounds memory and bandwidth in this process: what the
	// model sees is bounded far lower by maxLogLines, maxLineRunes and, in ai/,
	// the tool-result cap. It is large because Kubernetes applies LimitBytes
	// from the START of the tail window, so a small cap throws away the newest
	// lines, which are the ones that matter.
	maxLogBytes  = 256 * 1024
	maxLineRunes = 300
	maxEvents    = 20
)

// GetPodLogs returns the tail of the named pod's log, condensed (see
// CondenseLogs). tailLines is clamped to 1..100 (0 or less means 50) and at
// most 256 KiB is read; if that cut the read, the result starts with a line
// saying the newest lines may be missing. previous reads the last terminated instance of the
// container instead of the running one, which is where a crash loop's
// evidence is. An empty container leaves selection to the API server.
func GetPodLogs(ctx context.Context, clientset kubernetes.Interface, namespace, name, container string, tailLines int64, previous bool) (string, error) {
	switch {
	case tailLines <= 0:
		tailLines = defaultLogLines
	case tailLines > maxLogLines:
		tailLines = maxLogLines
	}
	limitBytes := int64(maxLogBytes)
	req := clientset.CoreV1().Pods(namespace).GetLogs(name, &corev1.PodLogOptions{
		Container: container, TailLines: &tailLines, LimitBytes: &limitBytes, Previous: previous,
	})
	stream, err := req.Stream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()

	// LimitBytes is honoured by a real API server but not by the fake
	// clientset; the reader enforces the same cap either way.
	data, err := io.ReadAll(io.LimitReader(stream, maxLogBytes+1))
	if len(data) <= maxLogBytes {
		return CondenseLogs(string(data), maxLogLines, maxLineRunes), err
	}
	// The cap cut the read: drop the partial last line (it would read as a
	// complete one) and tell the model the tail of the log is missing.
	data = data[:maxLogBytes]
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		data = data[:i+1]
	} else {
		data = nil
	}
	const warning = "[log read stopped at 256 KiB; the newest lines may be missing]"
	condensed := CondenseLogs(strings.ToValidUTF8(string(data), ""), maxLogLines, maxLineRunes)
	if condensed == "" {
		return warning, err
	}
	return warning + "\n" + condensed, err
}

// CondenseLogs shapes raw log text for a model: each line is cut to
// maxLineRunes runes (plus a "…"), runs of identical consecutive lines become
// "line  (x N)", and only the last maxLines of the result are kept. If any
// line was shortened or any line dropped it starts with ONE header,
// "[showing last N of M lines; K lines shortened]", so the reader knows the
// view is partial. M and N count lines after collapsing; K counts the raw
// lines that were cut. Nothing cut or dropped means no header.
func CondenseLogs(raw string, maxLines, maxLineRunes int) string {
	lines := strings.Split(raw, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1] // the newline that ends the last line
	}
	type entry struct {
		text string
		n    int
	}
	var entries []entry
	shortened := 0
	for _, line := range lines {
		line, cut := truncateRunes(line, maxLineRunes)
		if cut {
			shortened++
		}
		if last := len(entries) - 1; last >= 0 && entries[last].text == line {
			entries[last].n++
			continue
		}
		entries = append(entries, entry{line, 1})
	}

	total := len(entries)
	if total > maxLines {
		entries = entries[total-maxLines:]
	}
	shown := make([]string, len(entries))
	for i, e := range entries {
		shown[i] = e.text
		if e.n > 1 {
			shown[i] += fmt.Sprintf("  (x%d)", e.n)
		}
	}
	out := strings.Join(shown, "\n")
	if len(entries) < total || shortened > 0 {
		out = fmt.Sprintf("[showing last %d of %d lines; %d lines shortened]\n%s", len(entries), total, shortened, out)
	}
	return out
}

// truncateRunes keeps the first max runes of s (never splitting a rune) and
// appends "…" when it had to cut.
func truncateRunes(s string, max int) (string, bool) {
	if utf8.RuneCountInString(s) <= max {
		return s, false
	}
	return string([]rune(s)[:max]) + "…", true
}

type EventSummary struct {
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	Type      string `json:"type"`
	Count     int32  `json:"count"`
	Timestamp string `json:"timestamp"`
}

// eventTime is when the event last happened: LastTimestamp, or EventTime for
// the newer event API (which leaves LastTimestamp unset), or creation.
func eventTime(ev corev1.Event) time.Time {
	switch {
	case !ev.LastTimestamp.IsZero():
		return ev.LastTimestamp.Time
	case !ev.EventTime.IsZero():
		return ev.EventTime.Time
	}
	return ev.CreationTimestamp.Time
}

// GetPodEvents returns the newest 20 Events in namespace whose InvolvedObject
// is the named pod, newest first, each message cut to 300 runes. Filtered
// client-side rather than via a field selector — field
// selector support for Events is inconsistent across API server versions
// and isn't implemented by the fake clientset used in tests.
func GetPodEvents(ctx context.Context, clientset kubernetes.Interface, namespace, name string) ([]EventSummary, error) {
	events, err := clientset.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var matching []corev1.Event
	for _, ev := range events.Items {
		if ev.InvolvedObject.Kind == "Pod" && ev.InvolvedObject.Name == name {
			matching = append(matching, ev)
		}
	}
	slices.SortStableFunc(matching, func(a, b corev1.Event) int { return eventTime(b).Compare(eventTime(a)) })
	if len(matching) > maxEvents {
		matching = matching[:maxEvents]
	}
	var out []EventSummary
	for _, ev := range matching {
		message, _ := truncateRunes(ev.Message, maxLineRunes)
		out = append(out, EventSummary{
			Reason: ev.Reason, Message: message, Type: ev.Type, Count: ev.Count,
			Timestamp: eventTime(ev).String(),
		})
	}
	return out, nil
}

type PodSummary struct {
	Phase      string             `json:"phase"`
	Containers []ContainerSummary `json:"containers"`
}

type ContainerSummary struct {
	Name         string `json:"name"`
	Ready        bool   `json:"ready"`
	RestartCount int32  `json:"restart_count"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
}

// DescribePod returns a compact summary of the named pod's current status —
// enough for an LLM investigation loop to reason about without needing the
// full Pod object.
func DescribePod(ctx context.Context, clientset kubernetes.Interface, namespace, name string) (PodSummary, error) {
	pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return PodSummary{}, err
	}
	summary := PodSummary{Phase: string(pod.Status.Phase)}
	for _, cs := range pod.Status.ContainerStatuses {
		c := ContainerSummary{Name: cs.Name, Ready: cs.Ready, RestartCount: cs.RestartCount}
		switch {
		case cs.State.Waiting != nil:
			c.State, c.Reason = "waiting", cs.State.Waiting.Reason
		case cs.State.Running != nil:
			c.State = "running"
		case cs.State.Terminated != nil:
			c.State, c.Reason = "terminated", cs.State.Terminated.Reason
		}
		summary.Containers = append(summary.Containers, c)
	}
	return summary, nil
}

type DeploymentSummary struct {
	DeploymentName    string `json:"deployment_name"`
	CurrentImage      string `json:"current_image"`
	DesiredReplicas   int32  `json:"desired_replicas"`
	ReadyReplicas     int32  `json:"ready_replicas"`
	AvailableReplicas int32  `json:"available_replicas"`
	CurrentRevision   int64  `json:"current_revision"`
	// PreviousRevision is nil when no older revision exists (e.g. this is
	// the deployment's first-ever revision) — the clearest signal an LLM
	// has that rollback_deployment has nothing to roll back to.
	PreviousRevision *RevisionInfo `json:"previous_revision,omitempty"`
}

type RevisionInfo struct {
	Revision int64  `json:"revision"`
	Image    string `json:"image"`
}

// DescribeDeployment resolves podName's owning Deployment and summarizes
// its current rollout state plus, if one exists, the image the
// immediately-previous revision ran — concrete evidence an investigation
// can use to tell "this image was just changed and broke" (favors
// rollback_deployment) apart from "this never worked" (favors none),
// rather than guessing from a pod-level event label alone.
func DescribeDeployment(ctx context.Context, clientset kubernetes.Interface, namespace, podName string) (DeploymentSummary, error) {
	deploymentName, err := k8sresolve.OwningDeployment(ctx, clientset, namespace, podName)
	if err != nil {
		return DeploymentSummary{}, err
	}
	deployment, err := clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return DeploymentSummary{}, err
	}

	desired := int32(1)
	if deployment.Spec.Replicas != nil {
		desired = *deployment.Spec.Replicas
	}
	summary := DeploymentSummary{
		DeploymentName:    deploymentName,
		DesiredReplicas:   desired,
		ReadyReplicas:     deployment.Status.ReadyReplicas,
		AvailableReplicas: deployment.Status.AvailableReplicas,
	}
	if len(deployment.Spec.Template.Spec.Containers) > 0 {
		summary.CurrentImage = deployment.Spec.Template.Spec.Containers[0].Image
	}

	currentRevision, err := k8sresolve.Revision(deployment.Annotations)
	if err != nil {
		// No revision annotation at all — return what's known about
		// current state, just without revision history.
		return summary, nil
	}
	summary.CurrentRevision = currentRevision

	rsList, err := clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set(deployment.Spec.Selector.MatchLabels).String(),
	})
	if err != nil {
		return summary, err
	}
	var previous *appsv1.ReplicaSet
	var previousRevision int64
	for i := range rsList.Items {
		rs := &rsList.Items[i]
		if !k8sresolve.OwnedBy(rs.OwnerReferences, deployment.UID) {
			continue
		}
		rev, err := k8sresolve.Revision(rs.Annotations)
		if err != nil {
			continue
		}
		if rev < currentRevision && rev > previousRevision {
			previous, previousRevision = rs, rev
		}
	}
	if previous != nil && len(previous.Spec.Template.Spec.Containers) > 0 {
		summary.PreviousRevision = &RevisionInfo{
			Revision: previousRevision,
			Image:    previous.Spec.Template.Spec.Containers[0].Image,
		}
	}
	return summary, nil
}
