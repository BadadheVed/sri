// backend/tests/mcpexecute/client_test.go
package mcpexecute_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/execute"
	"sre-platform/backend/internal/mcpauth"
	"sre-platform/backend/internal/mcpexecute"
)

type restartPodInput struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type restartPodOutput struct {
	Status string `json:"status"`
}

type scaleDeploymentInput struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Replicas  int32  `json:"replicas"`
}

type scaleDeploymentOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type patchResourcesInput struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	MemoryLimit string `json:"memory_limit,omitempty"`
	CPULimit    string `json:"cpu_limit,omitempty"`
}

type patchResourcesOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type rollbackDeploymentInput struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type rollbackDeploymentOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type rolloutRestartInput struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type rolloutRestartOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type loosenProbesInput struct {
	Namespace           string `json:"namespace"`
	Name                string `json:"name"`
	Probe               string `json:"probe"`
	TimeoutSeconds      *int32 `json:"timeout_seconds,omitempty"`
	FailureThreshold    *int32 `json:"failure_threshold,omitempty"`
	InitialDelaySeconds *int32 `json:"initial_delay_seconds,omitempty"`
	PeriodSeconds       *int32 `json:"period_seconds,omitempty"`
}

type loosenProbesOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

// startTestServer spins up a real MCP server, over real HTTP, backed by a
// fake Kubernetes clientset — so the test below exercises the actual MCP
// wire protocol and bearer-token check, not a mock of them.
func startTestServer(t *testing.T, token string, clientset *fake.Clientset) *httptest.Server {
	t.Helper()
	executor := execute.NewExecutor(clientset)

	restartPod := func(ctx context.Context, req *mcp.CallToolRequest, input restartPodInput) (*mcp.CallToolResult, restartPodOutput, error) {
		if err := executor.RestartPod(ctx, input.Namespace, input.Name); err != nil {
			return nil, restartPodOutput{}, err
		}
		return nil, restartPodOutput{Status: "evicted"}, nil
	}

	scaleDeployment := func(ctx context.Context, req *mcp.CallToolRequest, input scaleDeploymentInput) (*mcp.CallToolResult, scaleDeploymentOutput, error) {
		deploymentName, err := executor.ScaleDeployment(ctx, input.Namespace, input.Name, input.Replicas)
		if err != nil {
			return nil, scaleDeploymentOutput{}, err
		}
		return nil, scaleDeploymentOutput{Status: "scaled", DeploymentName: deploymentName}, nil
	}

	patchResources := func(ctx context.Context, req *mcp.CallToolRequest, input patchResourcesInput) (*mcp.CallToolResult, patchResourcesOutput, error) {
		deploymentName, err := executor.PatchResources(ctx, input.Namespace, input.Name, input.MemoryLimit, input.CPULimit)
		if err != nil {
			return nil, patchResourcesOutput{}, err
		}
		return nil, patchResourcesOutput{Status: "patched", DeploymentName: deploymentName}, nil
	}

	rollbackDeployment := func(ctx context.Context, req *mcp.CallToolRequest, input rollbackDeploymentInput) (*mcp.CallToolResult, rollbackDeploymentOutput, error) {
		deploymentName, err := executor.RollbackDeployment(ctx, input.Namespace, input.Name)
		if err != nil {
			return nil, rollbackDeploymentOutput{}, err
		}
		return nil, rollbackDeploymentOutput{Status: "rolled_back", DeploymentName: deploymentName}, nil
	}

	rolloutRestart := func(ctx context.Context, req *mcp.CallToolRequest, input rolloutRestartInput) (*mcp.CallToolResult, rolloutRestartOutput, error) {
		deploymentName, err := executor.RolloutRestart(ctx, input.Namespace, input.Name)
		if err != nil {
			return nil, rolloutRestartOutput{}, err
		}
		return nil, rolloutRestartOutput{Status: "restarted", DeploymentName: deploymentName}, nil
	}

	loosenProbes := func(ctx context.Context, req *mcp.CallToolRequest, input loosenProbesInput) (*mcp.CallToolResult, loosenProbesOutput, error) {
		changes := map[string]int32{}
		for key, v := range map[string]*int32{
			"timeout_seconds": input.TimeoutSeconds, "failure_threshold": input.FailureThreshold,
			"initial_delay_seconds": input.InitialDelaySeconds, "period_seconds": input.PeriodSeconds,
		} {
			if v != nil {
				changes[key] = *v
			}
		}
		deploymentName, err := executor.LoosenProbes(ctx, input.Namespace, input.Name, input.Probe, changes)
		if err != nil {
			return nil, loosenProbesOutput{}, err
		}
		return nil, loosenProbesOutput{Status: "loosened", DeploymentName: deploymentName}, nil
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "sre-execute-test", Version: "v1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "restart_pod", Description: "test tool"}, restartPod)
	mcp.AddTool(server, &mcp.Tool{Name: "scale_deployment", Description: "test tool"}, scaleDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "patch_resources", Description: "test tool"}, patchResources)
	mcp.AddTool(server, &mcp.Tool{Name: "rollback_deployment", Description: "test tool"}, rollbackDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "rollout_restart", Description: "test tool"}, rolloutRestart)
	mcp.AddTool(server, &mcp.Tool{Name: "loosen_probes", Description: "test tool"}, loosenProbes)

	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return server }, nil)
	ts := httptest.NewServer(mcpauth.RequireBearerToken(token, handler))
	t.Cleanup(ts.Close)
	return ts
}

// deploymentsGVR is the GroupVersionResource fake.NewSimpleClientset registers
// Deployment objects under; used by newScaleAwareClientset below to address
// the object tracker directly.
var deploymentsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

// newScaleAwareClientset builds a fake clientset that also supports the
// Deployments().GetScale/UpdateScale calls execute.Executor.ScaleDeployment
// relies on.
//
// The generic fake object tracker's default reaction (k8s.io/client-go
// /testing.ObjectReaction) does not know about the "scale" subresource for
// typed clients: it dispatches purely on the Go action type (Get/Update),
// ignoring the subresource string, so a bare GetScale call fetches the
// stored object by its "deployments" GVR and then type-asserts it straight
// to *autoscalingv1.Scale — which panics ("interface conversion:
// runtime.Object is *v1.Deployment, not *v1.Scale"). This is a
// fake-clientset test-infrastructure gap, not a bug in ScaleDeployment:
// against a real API server the deployments/scale subresource is a real,
// distinct object and GetScale/UpdateScale work as written. This is a
// duplicate of the identical helper in
// backend/tests/execute/execute_test.go (package execute_test, which this
// package — mcpexecute_test — cannot import since it's a sibling _test
// package); see that file's comment for the full derivation.
func newScaleAwareClientset(objects ...runtime.Object) *fake.Clientset {
	clientset := fake.NewSimpleClientset(objects...)

	clientset.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		getAction, ok := action.(k8stesting.GetAction)
		if !ok || getAction.GetSubresource() != "scale" {
			return false, nil, nil
		}
		obj, err := clientset.Tracker().Get(deploymentsGVR, getAction.GetNamespace(), getAction.GetName())
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		var replicas int32
		if dep.Spec.Replicas != nil {
			replicas = *dep.Spec.Replicas
		}
		return true, &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Name: dep.Name, Namespace: dep.Namespace, UID: dep.UID, ResourceVersion: dep.ResourceVersion},
			Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
			Status:     autoscalingv1.ScaleStatus{Replicas: dep.Status.Replicas},
		}, nil
	})

	clientset.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		updateAction, ok := action.(k8stesting.UpdateAction)
		if !ok || updateAction.GetSubresource() != "scale" {
			return false, nil, nil
		}
		scale, ok := updateAction.GetObject().(*autoscalingv1.Scale)
		if !ok {
			return false, nil, nil
		}
		obj, err := clientset.Tracker().Get(deploymentsGVR, scale.Namespace, scale.Name)
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		newReplicas := scale.Spec.Replicas
		dep.Spec.Replicas = &newReplicas
		if err := clientset.Tracker().Update(deploymentsGVR, dep, scale.Namespace); err != nil {
			return true, nil, err
		}
		return true, scale, nil
	})

	return clientset
}

func TestClient_RestartPod_CallsToolOverMCP(t *testing.T) {
	ctx := context.Background()
	isController := true
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "web-1", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123", Controller: &isController}},
	}}
	clientset := fake.NewSimpleClientset(pod)

	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if err := client.RestartPod(ctx, "default", "web-1"); err != nil {
		t.Fatalf("RestartPod: %v", err)
	}

	var evicted bool
	for _, a := range clientset.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "pods" && a.GetSubresource() == "eviction" {
			evicted = true
		}
		if a.GetVerb() == "delete" {
			t.Errorf("restart_pod must evict, not delete: %v", a)
		}
	}
	if !evicted {
		t.Error("expected the MCP call to evict the pod through pods/eviction")
	}
}

func TestClient_NewClient_FailsWithWrongToken(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset()
	ts := startTestServer(t, "correct-token", clientset)

	_, err := mcpexecute.NewClient(ctx, ts.URL, "wrong-token")
	if err == nil {
		t.Fatal("expected NewClient to fail the MCP handshake when the bearer token is wrong")
	}
}

// TestClient_RestartPod_SurfacesToolError guards against a real pitfall in
// the go-sdk: a tool handler's returned error is encoded by ToolHandlerFor as
// CallToolResult.IsError with the message in Content, not as a Go error from
// session.CallTool. A RestartPod that only checked the transport-level error
// would treat a genuine Kubernetes failure as success — dangerous for a
// remediation client. Forcing the fake clientset's eviction to fail proves the
// error still reaches the caller.
func TestClient_RestartPod_SurfacesToolError(t *testing.T) {
	ctx := context.Background()
	isController := true
	clientset := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "web-1", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123", Controller: &isController}},
	}})
	clientset.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated api server failure")
	})

	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if err := client.RestartPod(ctx, "default", "web-1"); err == nil {
		t.Fatal("expected RestartPod to surface the tool-level error, got nil")
	}
}

// TestClient_ScaleDeployment_CallsToolAndReturnsDeploymentName seeds the same
// Deployment/ReplicaSet/Pod chain as Task 3's
// TestScaleDeployment_ResolvesOwnerAndUpdatesReplicaCount, round-trips a real
// scale_deployment MCP call, and asserts both the returned deployment name
// and the actual replica count change on the (scale-aware fake) cluster.
func TestClient_ScaleDeployment_CallsToolAndReturnsDeploymentName(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")
	var initialReplicas int32 = 2

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec:       appsv1.DeploymentSpec{Replicas: &initialReplicas},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123-xyz",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
		},
	}

	clientset := newScaleAwareClientset(deployment, rs, pod)
	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// 2 -> 4 is exactly the scale-up cap (max(2x2, 2+2)); 5 would be refused.
	name, err := client.ScaleDeployment(ctx, "default", "web-abc123-xyz", 4)
	if err != nil {
		t.Fatalf("ScaleDeployment: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after scale: %v", err)
	}
	if updated.Spec.Replicas == nil || *updated.Spec.Replicas != 4 {
		t.Errorf("expected replicas == 4, got %v", updated.Spec.Replicas)
	}

	// The executor's refusals come back through the tool as an error, and the
	// Deployment is left as it was.
	for _, replicas := range []int32{0, 9} {
		if _, err := client.ScaleDeployment(ctx, "default", "web-abc123-xyz", replicas); err == nil {
			t.Errorf("expected scale to %d to be refused (zero, and 9 is over the cap from 4)", replicas)
		}
	}
	after, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after refused scales: %v", err)
	}
	if after.Spec.Replicas == nil || *after.Spec.Replicas != 4 {
		t.Errorf("a refused scale changed the replicas to %v, want 4", after.Spec.Replicas)
	}
}

// TestClient_PatchResources_CallsToolAndReturnsDeploymentName asserts both
// the returned deployment name and that the cluster's container memory
// limit actually changed via a real patch_resources MCP round trip.
func TestClient_PatchResources_CallsToolAndReturnsDeploymentName(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{
						Name: "app",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceMemory: resource.MustParse("512Mi"),
								corev1.ResourceCPU:    resource.MustParse("1"),
							},
						},
					},
				}},
			},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123-xyz",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
		},
	}

	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	name, err := client.PatchResources(ctx, "default", "web-abc123-xyz", "1Gi", "")
	if err != nil {
		t.Fatalf("PatchResources: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after patch: %v", err)
	}
	wantMemory := resource.MustParse("1Gi")
	got := updated.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory]
	if got.Cmp(wantMemory) != 0 {
		t.Errorf("expected memory limit %s, got %s", wantMemory.String(), got.String())
	}
}

// TestClient_RollbackDeployment_CallsToolAndReturnsDeploymentName asserts
// both the returned deployment name and that the cluster's pod template
// actually reverted to the immediately previous revision's image via a real
// rollback_deployment MCP round trip.
func TestClient_RollbackDeployment_CallsToolAndReturnsDeploymentName(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "web",
			Namespace:   "default",
			UID:         depUID,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:v2"}}},
			},
		},
	}
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-rev1",
			Namespace:       "default",
			Labels:          map[string]string{"app": "web"},
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:v1"}}},
			},
		},
	}
	rs2 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-rev2",
			Namespace:       "default",
			Labels:          map[string]string{"app": "web"},
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:v2"}}},
			},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-rev2-xyz",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-rev2"}},
		},
	}

	clientset := fake.NewSimpleClientset(deployment, rs1, rs2, pod)
	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	name, err := client.RollbackDeployment(ctx, "default", "web-rev2-xyz")
	if err != nil {
		t.Fatalf("RollbackDeployment: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after rollback: %v", err)
	}
	if got := updated.Spec.Template.Spec.Containers[0].Image; got != "app:v1" {
		t.Errorf("expected rollback to app:v1 (the immediately previous revision), got %s", got)
	}
}

// TestClient_ScaleDeployment_SurfacesToolError mirrors
// TestClient_RestartPod_SurfacesToolError: a pod with no ReplicaSet owner
// makes executor.ScaleDeployment fail, the tool handler returns that error,
// the SDK encodes it as CallToolResult.IsError, and callTool's shared
// error-surfacing path must turn that back into a non-nil Go error for the
// caller. This is the only one of the three new methods that needs this
// specific proof — callTool's error path is shared code, already exercised
// once here and once for restart_pod.
func TestClient_ScaleDeployment_SurfacesToolError(t *testing.T) {
	ctx := context.Background()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "orphan", Namespace: "default"},
	}
	clientset := fake.NewSimpleClientset(pod)
	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := client.ScaleDeployment(ctx, "default", "orphan", 3); err == nil {
		t.Fatal("expected ScaleDeployment to surface the tool-level error, got nil")
	}
}

// TestClient_RolloutRestart_CallsToolAndReturnsDeploymentName round-trips a
// real rollout_restart MCP call and checks both the returned deployment name
// and that the pod template was stamped on the (fake) cluster.
func TestClient_RolloutRestart_CallsToolAndReturnsDeploymentName(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")
	replicas := int32(3)

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123-xyz",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
		},
	}

	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	name, err := client.RolloutRestart(ctx, "default", "web-abc123-xyz")
	if err != nil {
		t.Fatalf("RolloutRestart: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after restart: %v", err)
	}
	if updated.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Errorf("expected restartedAt on the pod template, got %v", updated.Spec.Template.Annotations)
	}
}

// A refusal (here: a single replica) must reach the caller as an error.
func TestClient_RolloutRestart_SurfacesRefusal(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")
	replicas := int32(1)
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc123", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
	}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc123-xyz", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
	}}
	ts := startTestServer(t, "test-token", fake.NewSimpleClientset(deployment, rs, pod))

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.RolloutRestart(ctx, "default", "web-abc123-xyz"); err == nil || !strings.Contains(err.Error(), "needs a human") {
		t.Fatalf("expected the refusal to reach the caller, got: %v", err)
	}
}

func loosenFixture(timeout int32) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
	depUID := types.UID("dep-uid-1")
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:           "app",
			LivenessProbe:  &corev1.Probe{TimeoutSeconds: timeout, PeriodSeconds: 10, FailureThreshold: 3},
			ReadinessProbe: &corev1.Probe{TimeoutSeconds: 1},
		}}}}},
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc123", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
	}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc123-xyz", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
	}}
	return deployment, rs, pod
}

// TestClient_LoosenProbes_CallsToolAndReturnsDeploymentName round-trips a real
// loosen_probes MCP call: the chosen probe's fields are raised on the (fake)
// cluster, the other probe is left alone, and the Deployment name comes back.
func TestClient_LoosenProbes_CallsToolAndReturnsDeploymentName(t *testing.T) {
	ctx := context.Background()
	deployment, rs, pod := loosenFixture(1)
	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	ts := startTestServer(t, "test-token", clientset)

	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	name, err := client.LoosenProbes(ctx, "default", "web-abc123-xyz", "liveness", map[string]int32{"timeout_seconds": 8, "failure_threshold": 6})
	if err != nil {
		t.Fatalf("LoosenProbes: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}
	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := updated.Spec.Template.Spec.Containers[0]
	if c.LivenessProbe.TimeoutSeconds != 8 || c.LivenessProbe.FailureThreshold != 6 || c.LivenessProbe.PeriodSeconds != 10 {
		t.Errorf("liveness probe = %+v, want timeout 8, threshold 6, period untouched", c.LivenessProbe)
	}
	if c.ReadinessProbe.TimeoutSeconds != 1 {
		t.Errorf("readiness probe must be untouched: %+v", c.ReadinessProbe)
	}
}

// Only the requested fields travel: an absent field is not sent as zero, which
// the executor would reject as out of range.
func TestClient_LoosenProbes_SendsOnlyTheRequestedFields(t *testing.T) {
	ctx := context.Background()
	deployment, rs, pod := loosenFixture(1)
	ts := startTestServer(t, "test-token", fake.NewSimpleClientset(deployment, rs, pod))
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.LoosenProbes(ctx, "default", "web-abc123-xyz", "liveness", map[string]int32{"period_seconds": 30}); err != nil {
		t.Fatalf("a single field must be enough: %v", err)
	}
}

// A refusal (nothing to raise, bad value) must reach the caller as an error.
func TestClient_LoosenProbes_SurfacesRefusals(t *testing.T) {
	ctx := context.Background()
	deployment, rs, pod := loosenFixture(20)
	ts := startTestServer(t, "test-token", fake.NewSimpleClientset(deployment, rs, pod))
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.LoosenProbes(ctx, "default", "web-abc123-xyz", "liveness", map[string]int32{"timeout_seconds": 5}); err == nil || !strings.Contains(err.Error(), "nothing to loosen") {
		t.Fatalf("want the nothing-to-loosen refusal, got: %v", err)
	}
	if _, err := client.LoosenProbes(ctx, "default", "web-abc123-xyz", "liveness", map[string]int32{"timeout_seconds": 99}); err == nil || !strings.Contains(err.Error(), "timeout_seconds") {
		t.Fatalf("want the range error naming the field, got: %v", err)
	}
}
