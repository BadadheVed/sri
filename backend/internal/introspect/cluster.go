package introspect

// Cluster-wide, compact, bounded list tools. Same rule as introspect.go: only
// List calls, nothing here can create, update, patch or delete.
//
// Every list is bounded twice: the API is walked in pages of pageSize and
// never past maxScan objects, and what is returned is cut to the caller's
// limit. Only a short, fixed set of fields leaves this package: no env values,
// annotations or labels, and free-text messages are cut to maxMessage chars.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/client-go/kubernetes"
)

const (
	defaultListLimit    = 100
	maxListLimit        = 200
	pageSize            = 500  // the API Limit option on every list call
	maxScan             = 5000 // objects walked per list, however many pages that takes
	maxMessage          = 200
	overviewPods        = 20
	overviewDeployments = 10
)

// List is the shared envelope of the list tools. Total counts the matching
// objects that were looked at; Truncated is true when Items is shorter than
// that, or when the scan stopped at maxScan before the end of the cluster.
type List[T any] struct {
	Items     []T  `json:"items"`
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
}

type (
	PodList        = List[PodItem]
	DeploymentList = List[DeploymentItem]
	NodeList       = List[NodeItem]
)

type NamespaceSummary struct {
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	PodCount int    `json:"pod_count"`
}

type PodItem struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Ready     string `json:"ready"` // ready containers / containers, e.g. "1/2"
	Restarts  int32  `json:"restarts"`
	// Status is the reason the pod is in trouble (CrashLoopBackOff,
	// ImagePullBackOff, OOMKilled, Unschedulable, Evicted, NotReady, ...), or
	// Running / Completed / Terminating when it is not.
	Status  string `json:"status"`
	Node    string `json:"node,omitempty"`
	Age     string `json:"age"`
	Message string `json:"message,omitempty"`

	unhealthy bool
}

type DeploymentItem struct {
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Ready     string   `json:"ready"` // ready replicas / desired replicas
	UpToDate  int32    `json:"up_to_date"`
	Available int32    `json:"available"`
	Images    []string `json:"images"`
	Age       string   `json:"age"`

	unhealthy bool
}

type NodeItem struct {
	Name           string   `json:"name"`
	Ready          string   `json:"ready"` // the Ready condition: True, False or Unknown
	Roles          []string `json:"roles,omitempty"`
	KubeletVersion string   `json:"kubelet_version"`
	// Pressure lists the pressure conditions that are currently true.
	Pressure          []string `json:"pressure,omitempty"`
	AllocatableCPU    string   `json:"allocatable_cpu"`
	AllocatableMemory string   `json:"allocatable_memory"`

	unhealthy bool
}

type Overview struct {
	Nodes       NodeCounts       `json:"nodes"`
	Namespaces  int              `json:"namespaces"`
	Pods        PodCounts        `json:"pods"`
	Deployments DeploymentCounts `json:"deployments"`
	// The worst offenders only; the counts above say how many there are.
	UnhealthyPods        []PodItem        `json:"unhealthy_pods"`
	UnhealthyDeployments []DeploymentItem `json:"unhealthy_deployments"`
	// Partial is true when a cluster was too big to count in full.
	Partial bool `json:"partial,omitempty"`
	// Errors names each section that could not be read ("nodes: ... forbidden")
	// and gives the cause on one line. That section is then all zeros, which
	// means "unknown", not "none". Absent when everything was read.
	Errors []string `json:"errors,omitempty"`
}

type NodeCounts struct {
	Ready int `json:"ready"`
	Total int `json:"total"`
}

type PodCounts struct {
	Total     int            `json:"total"`
	ByPhase   map[string]int `json:"by_phase"`
	Unhealthy int            `json:"unhealthy"`
}

type DeploymentCounts struct {
	Total     int `json:"total"`
	Healthy   int `json:"healthy"`
	Unhealthy int `json:"unhealthy"`
}

// --- shared helpers --------------------------------------------------------------

// scan walks one paged list call: pageSize objects per request, at most
// maxScan objects in all. more reports that the cap, not the end of the list,
// stopped the walk.
func scan[T any](list func(metav1.ListOptions) (items []T, next string, err error), visit func(*T)) (more bool, err error) {
	opts := metav1.ListOptions{Limit: pageSize}
	seen := 0
	for {
		items, next, err := list(opts)
		if err != nil {
			return false, err
		}
		for i := range items {
			visit(&items[i])
		}
		seen += len(items)
		if next == "" {
			return false, nil
		}
		if seen >= maxScan {
			return true, nil
		}
		opts.Continue = next
	}
}

func scanPods(ctx context.Context, cs kubernetes.Interface, namespace string, visit func(*corev1.Pod)) (bool, error) {
	return scan(func(o metav1.ListOptions) ([]corev1.Pod, string, error) {
		l, err := cs.CoreV1().Pods(namespace).List(ctx, o)
		if err != nil {
			return nil, "", err
		}
		return l.Items, l.Continue, nil
	}, visit)
}

func scanDeployments(ctx context.Context, cs kubernetes.Interface, namespace string, visit func(*appsv1.Deployment)) (bool, error) {
	return scan(func(o metav1.ListOptions) ([]appsv1.Deployment, string, error) {
		l, err := cs.AppsV1().Deployments(namespace).List(ctx, o)
		if err != nil {
			return nil, "", err
		}
		return l.Items, l.Continue, nil
	}, visit)
}

func scanNodes(ctx context.Context, cs kubernetes.Interface, visit func(*corev1.Node)) (bool, error) {
	return scan(func(o metav1.ListOptions) ([]corev1.Node, string, error) {
		l, err := cs.CoreV1().Nodes().List(ctx, o)
		if err != nil {
			return nil, "", err
		}
		return l.Items, l.Continue, nil
	}, visit)
}

func scanNamespaces(ctx context.Context, cs kubernetes.Interface, visit func(*corev1.Namespace)) (bool, error) {
	return scan(func(o metav1.ListOptions) ([]corev1.Namespace, string, error) {
		l, err := cs.CoreV1().Namespaces().List(ctx, o)
		if err != nil {
			return nil, "", err
		}
		return l.Items, l.Continue, nil
	}, visit)
}

func clampLimit(limit int) int {
	switch {
	case limit <= 0:
		return defaultListLimit
	case limit > maxListLimit:
		return maxListLimit
	}
	return limit
}

// ranked puts unhealthy items first, then orders by namespace and name, and
// cuts the result to limit.
func ranked[T any](items []T, key func(T) (unhealthy bool, namespace, name string), limit int, more bool) List[T] {
	slices.SortFunc(items, func(a, b T) int {
		ua, nsa, na := key(a)
		ub, nsb, nb := key(b)
		if ua != ub {
			if ua {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(nsa, nsb), cmp.Compare(na, nb))
	})
	out := List[T]{Total: len(items), Truncated: more}
	if len(items) > limit {
		items, out.Truncated = items[:limit], true
	}
	if items == nil {
		items = []T{}
	}
	out.Items = items
	return out
}

func podKey(p PodItem) (bool, string, string)               { return p.unhealthy, p.Namespace, p.Name }
func deploymentKey(d DeploymentItem) (bool, string, string) { return d.unhealthy, d.Namespace, d.Name }
func nodeKey(n NodeItem) (bool, string, string)             { return n.unhealthy, "", n.Name }

// message makes free text safe to hand to a model: one line, at most
// maxMessage characters.
func message(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxMessage {
		return s
	}
	return string([]rune(s)[:maxMessage-3]) + "..."
}

func age(t metav1.Time) string {
	if t.IsZero() {
		return ""
	}
	return duration.ShortHumanDuration(time.Since(t.Time))
}

// --- pods ------------------------------------------------------------------------------

// podStatus names what is wrong with a pod the way kubectl's STATUS column
// does, but prefers the root cause the kubelet recorded: a crash-looping
// container whose last run was OOM-killed is reported as OOMKilled. Messages
// are only ever the kubelet's or the scheduler's, never text an app wrote.
func podStatus(p *corev1.Pod, ready, total int) (status, msg string, unhealthy bool) {
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		return "Completed", "", false
	case corev1.PodFailed:
		return cmp.Or(p.Status.Reason, "Failed"), p.Status.Message, true
	}
	if p.DeletionTimestamp != nil {
		return "Terminating", "", false
	}
	for _, group := range []struct {
		prefix   string
		statuses []corev1.ContainerStatus
	}{{"Init:", p.Status.InitContainerStatuses}, {"", p.Status.ContainerStatuses}} {
		for _, cs := range group.statuses {
			if reason, m := stuck(cs); reason != "" {
				return group.prefix + reason, m, true
			}
		}
	}
	switch p.Status.Phase {
	case corev1.PodPending:
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
				return cmp.Or(c.Reason, "Pending"), c.Message, true
			}
		}
		return "Pending", "", true
	case corev1.PodRunning:
		if ready < total {
			return "NotReady", "", true
		}
		return "Running", "", false
	}
	return string(p.Status.Phase), "", true
}

// stuck returns why one container is waiting or has failed, "" if it is fine.
func stuck(cs corev1.ContainerStatus) (reason, msg string) {
	switch w, t := cs.State.Waiting, cs.State.Terminated; {
	case w != nil && w.Reason != "" && w.Reason != "PodInitializing":
		reason, msg = w.Reason, w.Message
		if last := cs.LastTerminationState.Terminated; reason == "CrashLoopBackOff" && last != nil && last.Reason == "OOMKilled" {
			reason = "OOMKilled"
		}
	case t != nil && t.ExitCode != 0:
		reason = cmp.Or(t.Reason, "Error")
	}
	return reason, msg
}

func podItem(p *corev1.Pod) PodItem {
	ready, restarts := 0, int32(0)
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Ready {
			ready++
		}
		restarts += cs.RestartCount
	}
	total := len(p.Spec.Containers)
	status, msg, unhealthy := podStatus(p, ready, total)
	return PodItem{
		Namespace: p.Namespace, Name: p.Name, Phase: string(p.Status.Phase),
		Ready: fmt.Sprintf("%d/%d", ready, total), Restarts: restarts,
		Status: status, Node: p.Spec.NodeName, Age: age(p.CreationTimestamp),
		Message: message(msg), unhealthy: unhealthy,
	}
}

// ListPods lists pods in namespace ("" = every namespace), unhealthy ones
// first. unhealthyOnly drops the healthy ones; limit defaults to 100 and is
// capped at 200.
func ListPods(ctx context.Context, cs kubernetes.Interface, namespace string, unhealthyOnly bool, limit int) (PodList, error) {
	var items []PodItem
	more, err := scanPods(ctx, cs, namespace, func(p *corev1.Pod) {
		if it := podItem(p); it.unhealthy || !unhealthyOnly {
			items = append(items, it)
		}
	})
	if err != nil {
		return PodList{}, err
	}
	return ranked(items, podKey, clampLimit(limit), more), nil
}

// --- deployments --------------------------------------------------------------------------

func deploymentItem(d *appsv1.Deployment) DeploymentItem {
	desired := int32(1) // what the API defaults an unset replica count to
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	images := make([]string, 0, len(d.Spec.Template.Spec.Containers))
	for _, c := range d.Spec.Template.Spec.Containers {
		images = append(images, c.Image)
	}
	return DeploymentItem{
		Namespace: d.Namespace, Name: d.Name,
		Ready:    fmt.Sprintf("%d/%d", d.Status.ReadyReplicas, desired),
		UpToDate: d.Status.UpdatedReplicas, Available: d.Status.AvailableReplicas,
		Images: images, Age: age(d.CreationTimestamp),
		unhealthy: d.Status.ReadyReplicas < desired,
	}
}

// ListDeployments is ListPods for Deployments. A deployment is unhealthy when
// fewer replicas are ready than desired.
func ListDeployments(ctx context.Context, cs kubernetes.Interface, namespace string, unhealthyOnly bool, limit int) (DeploymentList, error) {
	var items []DeploymentItem
	more, err := scanDeployments(ctx, cs, namespace, func(d *appsv1.Deployment) {
		if it := deploymentItem(d); it.unhealthy || !unhealthyOnly {
			items = append(items, it)
		}
	})
	if err != nil {
		return DeploymentList{}, err
	}
	return ranked(items, deploymentKey, clampLimit(limit), more), nil
}

// --- nodes -----------------------------------------------------------------------------------

var pressureConditions = []corev1.NodeConditionType{corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure}

func nodeReady(n *corev1.Node) string {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return string(c.Status)
		}
	}
	return string(corev1.ConditionUnknown)
}

func nodeItem(n *corev1.Node) NodeItem {
	const rolePrefix = "node-role.kubernetes.io/"
	var roles, pressure []string
	for label := range n.Labels {
		if role, ok := strings.CutPrefix(label, rolePrefix); ok && role != "" {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	for _, kind := range pressureConditions {
		for _, c := range n.Status.Conditions {
			if c.Type == kind && c.Status == corev1.ConditionTrue {
				pressure = append(pressure, string(kind))
			}
		}
	}
	ready := nodeReady(n)
	return NodeItem{
		Name: n.Name, Ready: ready, Roles: roles, KubeletVersion: n.Status.NodeInfo.KubeletVersion,
		Pressure:          pressure,
		AllocatableCPU:    n.Status.Allocatable.Cpu().String(),
		AllocatableMemory: n.Status.Allocatable.Memory().String(),
		unhealthy:         ready != string(corev1.ConditionTrue) || len(pressure) > 0,
	}
}

// ListNodes lists up to 200 nodes, not-ready or under pressure first. It
// leaves out a per-node pod count: that would need a pod list of its own.
func ListNodes(ctx context.Context, cs kubernetes.Interface) (NodeList, error) {
	var items []NodeItem
	more, err := scanNodes(ctx, cs, func(n *corev1.Node) { items = append(items, nodeItem(n)) })
	if err != nil {
		return NodeList{}, err
	}
	return ranked(items, nodeKey, maxListLimit, more), nil
}

// --- namespaces -------------------------------------------------------------------------------

// ListNamespaces returns up to 200 namespaces by name with their pod counts.
// ClusterOverview reports the true namespace total; pod counts only cover the
// first maxScan pods of a very large cluster.
func ListNamespaces(ctx context.Context, cs kubernetes.Interface) ([]NamespaceSummary, error) {
	pods := map[string]int{}
	if _, err := scanPods(ctx, cs, "", func(p *corev1.Pod) { pods[p.Namespace]++ }); err != nil {
		return nil, err
	}
	out := []NamespaceSummary{}
	if _, err := scanNamespaces(ctx, cs, func(ns *corev1.Namespace) {
		out = append(out, NamespaceSummary{Name: ns.Name, Phase: string(ns.Status.Phase), PodCount: pods[ns.Name]})
	}); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b NamespaceSummary) int { return cmp.Compare(a.Name, b.Name) })
	return out[:min(len(out), maxListLimit)], nil
}

// --- overview ------------------------------------------------------------------------------------

// ClusterOverview is the one cheap digest to start from when asked for the
// state of the cluster: counts, plus only the worst pods and deployments.
//
// A list the service account may not read (say nodes, with no RBAC rule for
// them) must not hide the rest: each of the four sections is read on its own,
// the ones that failed are named in Errors with a zero section, and only when
// none could be read is it an error. A section that fails halfway is zeroed
// too, so a partial count is never mistaken for a real one.
func ClusterOverview(ctx context.Context, cs kubernetes.Interface) (Overview, error) {
	ov := Overview{Pods: PodCounts{ByPhase: map[string]int{}}, UnhealthyPods: []PodItem{}, UnhealthyDeployments: []DeploymentItem{}}
	var firstErr error
	fail := func(section string, err error) {
		if firstErr == nil {
			firstErr = err
		}
		ov.Errors = append(ov.Errors, section+": "+message(err.Error()))
	}

	var nodes NodeCounts
	moreNodes, err := scanNodes(ctx, cs, func(n *corev1.Node) {
		nodes.Total++
		if nodeReady(n) == string(corev1.ConditionTrue) {
			nodes.Ready++
		}
	})
	if err != nil {
		fail("nodes", err)
	} else {
		ov.Nodes = nodes
	}

	var namespaces int
	moreNamespaces, err := scanNamespaces(ctx, cs, func(*corev1.Namespace) { namespaces++ })
	if err != nil {
		fail("namespaces", err)
	} else {
		ov.Namespaces = namespaces
	}

	pods, podCounts := []PodItem(nil), PodCounts{ByPhase: map[string]int{}}
	morePods, err := scanPods(ctx, cs, "", func(p *corev1.Pod) {
		podCounts.Total++
		podCounts.ByPhase[string(p.Status.Phase)]++
		if it := podItem(p); it.unhealthy {
			pods = append(pods, it)
		}
	})
	if err != nil {
		fail("pods", err)
	} else {
		podCounts.Unhealthy = len(pods)
		ov.Pods = podCounts
		ov.UnhealthyPods = ranked(pods, podKey, overviewPods, false).Items
	}

	var deployments []DeploymentItem
	deploymentCounts := DeploymentCounts{}
	moreDeployments, err := scanDeployments(ctx, cs, "", func(d *appsv1.Deployment) {
		deploymentCounts.Total++
		if it := deploymentItem(d); it.unhealthy {
			deployments = append(deployments, it)
		}
	})
	if err != nil {
		fail("deployments", err)
	} else {
		deploymentCounts.Unhealthy = len(deployments)
		deploymentCounts.Healthy = deploymentCounts.Total - deploymentCounts.Unhealthy
		ov.Deployments = deploymentCounts
		ov.UnhealthyDeployments = ranked(deployments, deploymentKey, overviewDeployments, false).Items
	}

	if len(ov.Errors) == 4 {
		return Overview{}, firstErr
	}
	ov.Partial = moreNodes || moreNamespaces || morePods || moreDeployments
	return ov, nil
}
