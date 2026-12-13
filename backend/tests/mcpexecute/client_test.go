// backend/tests/mcpexecute/client_test.go
package mcpexecute_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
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

type setImagePullSecretInput struct {
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
	SecretName string `json:"secret_name"`
}

type setImagePullSecretOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type cleanupFailedPodInput struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	ExpectedUID string `json:"expected_uid"`
}

type cleanupFailedPodOutput struct {
	Status string `json:"status"`
}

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

type suspendCronJobInput struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type suspendCronJobOutput struct {
	Status      string `json:"status"`
	CronJobName string `json:"cronjob_name"`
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

	suspendCronJob := func(ctx context.Context, req *mcp.CallToolRequest, input suspendCronJobInput) (*mcp.CallToolResult, suspendCronJobOutput, error) {
		cronJobName, err := executor.SuspendCronJob(ctx, input.Namespace, input.Name)
		if err != nil {
			return nil, suspendCronJobOutput{}, err
		}
		return nil, suspendCronJobOutput{Status: "suspended", CronJobName: cronJobName}, nil
	}

	setImagePullSecret := func(ctx context.Context, req *mcp.CallToolRequest, input setImagePullSecretInput) (*mcp.CallToolResult, setImagePullSecretOutput, error) {
		if err := executor.SetImagePullSecret(ctx, input.Namespace, input.Deployment, input.SecretName); err != nil {
			return nil, setImagePullSecretOutput{}, err
		}
		return nil, setImagePullSecretOutput{Status: "set", DeploymentName: input.Deployment}, nil
	}

	cleanupFailedPod := func(ctx context.Context, req *mcp.CallToolRequest, input cleanupFailedPodInput) (*mcp.CallToolResult, cleanupFailedPodOutput, error) {
		if err := executor.CleanupFailedPod(ctx, input.Namespace, input.Name, input.ExpectedUID); err != nil {
			return nil, cleanupFailedPodOutput{}, err
		}
		return nil, cleanupFailedPodOutput{Status: "cleaned_up"}, nil
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "sre-execute-test", Version: "v1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "restart_pod", Description: "test tool"}, restartPod)
	mcp.AddTool(server, &mcp.Tool{Name: "scale_deployment", Description: "test tool"}, scaleDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "patch_resources", Description: "test tool"}, patchResources)
	mcp.AddTool(server, &mcp.Tool{Name: "rollback_deployment", Description: "test tool"}, rollbackDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "rollout_restart", Description: "test tool"}, rolloutRestart)
	mcp.AddTool(server, &mcp.Tool{Name: "loosen_probes", Description: "test tool"}, loosenProbes)
	mcp.AddTool(server, &mcp.Tool{Name: "suspend_cronjob", Description: "test tool"}, suspendCronJob)
	mcp.AddTool(server, &mcp.Tool{Name: "set_image_pull_secret", Description: "test tool"}, setImagePullSecret)
	mcp.AddTool(server, &mcp.Tool{Name: "cleanup_failed_pod", Description: "test tool"}, cleanupFailedPod)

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

func suspendFixture(failedRuns int) []runtime.Object {
	uid := types.UID("cron-uid-1")
	suspended := false
	objs := []runtime.Object{&batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "default", UID: uid},
		Spec:       batchv1.CronJobSpec{Schedule: "0 2 * * *", Suspend: &suspended},
	}}
	for i := 0; i < 3; i++ {
		cond := batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}
		if i < failedRuns {
			cond = batchv1.JobCondition{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}
		}
		objs = append(objs, &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("nightly-%d", i), Namespace: "default",
				CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Duration(i) * time.Hour)),
				OwnerReferences:   []metav1.OwnerReference{{Kind: "CronJob", Name: "nightly", UID: uid}},
			},
			Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{cond}},
		})
	}
	return objs
}

// TestClient_SuspendCronJob_CallsToolAndReturnsCronJobName round-trips a real
// suspend_cronjob MCP call: the Job name goes in, the owning CronJob's name
// comes back and it is suspended on the (fake) cluster.
func TestClient_SuspendCronJob_CallsToolAndReturnsCronJobName(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(suspendFixture(3)...)
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	name, err := client.SuspendCronJob(ctx, "default", "nightly-0")
	if err != nil {
		t.Fatalf("SuspendCronJob: %v", err)
	}
	if name != "nightly" {
		t.Errorf("cronjob name = %q, want nightly", name)
	}
	cj, err := clientset.BatchV1().CronJobs("default").Get(ctx, "nightly", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cj.Spec.Suspend == nil || !*cj.Spec.Suspend {
		t.Error("the CronJob must be suspended")
	}
}

// The guard's refusal reaches the caller as an error, and nothing changes.
func TestClient_SuspendCronJob_SurfacesTheGuardRefusal(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(suspendFixture(2)...)
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.SuspendCronJob(ctx, "default", "nightly-0"); err == nil || !strings.Contains(err.Error(), "needs a human") {
		t.Fatalf("want the guard refusal, got: %v", err)
	}
	cj, _ := clientset.BatchV1().CronJobs("default").Get(ctx, "nightly", metav1.GetOptions{})
	if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
		t.Error("a refused call must not suspend the CronJob")
	}
}

func pullSecretObjects() []runtime.Object {
	return []runtime.Object{
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "registry.example.com/web:1"}},
			}}},
		},
		&corev1.ServiceAccount{
			ObjectMeta:       metav1.ObjectMeta{Name: "default", Namespace: "shop"},
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}},
		},
	}
}

// A real set_image_pull_secret MCP round trip adds the chosen name.
func TestClient_SetImagePullSecret_AddsTheName(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(pullSecretObjects()...)
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.SetImagePullSecret(ctx, "shop", "web", "regcred"); err != nil {
		t.Fatalf("SetImagePullSecret: %v", err)
	}
	d, err := clientset.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ps := d.Spec.Template.Spec.ImagePullSecrets; len(ps) != 1 || ps[0].Name != "regcred" {
		t.Fatalf("imagePullSecrets = %+v, want [regcred]", ps)
	}
}

// A name nobody in the namespace uses is refused by the server and reaches the
// caller as an error; nothing changes.
func TestClient_SetImagePullSecret_SurfacesTheRefusal(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(pullSecretObjects()...)
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.SetImagePullSecret(ctx, "shop", "web", "made-up"); err == nil || !strings.Contains(err.Error(), "needs a human") {
		t.Fatalf("want the refusal, got: %v", err)
	}
	d, _ := clientset.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
	if len(d.Spec.Template.Spec.ImagePullSecrets) != 0 {
		t.Error("a refused call must not add anything")
	}
}

func failedControlledPod(name string, phase corev1.PodPhase) *corev1.Pod {
	yes := true
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "shop", UID: types.UID("uid-" + name),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-1", Controller: &yes}},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

// A real cleanup_failed_pod MCP round trip evicts the dead pod, with a UID
// precondition, and only it. The fake clientset records an eviction as a create
// on pods/eviction and does not remove the pod, so the call is what is asserted.
func TestClient_CleanupFailedPod_EvictsTheFailedPod(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(failedControlledPod("web-abc-1", corev1.PodFailed), failedControlledPod("web-abc-2", corev1.PodRunning))
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.CleanupFailedPod(ctx, "shop", "web-abc-1", "uid-web-abc-1"); err != nil {
		t.Fatalf("CleanupFailedPod: %v", err)
	}
	var evicted []*policyv1.Eviction
	for _, a := range clientset.Actions() {
		if a.GetResource().Resource == "pods" && a.GetVerb() == "delete" {
			t.Errorf("a direct pod delete was made: %v", a)
		}
		if c, ok := a.(k8stesting.CreateAction); ok && a.GetSubresource() == "eviction" {
			evicted = append(evicted, c.GetObject().(*policyv1.Eviction))
		}
	}
	if len(evicted) != 1 || evicted[0].Name != "web-abc-1" ||
		evicted[0].DeleteOptions == nil || evicted[0].DeleteOptions.Preconditions == nil ||
		evicted[0].DeleteOptions.Preconditions.UID == nil || *evicted[0].DeleteOptions.Preconditions.UID != "uid-web-abc-1" {
		t.Fatalf("evictions = %+v, want exactly one for web-abc-1 with its UID precondition", evicted)
	}
}

// The executor's refusal (a Running pod) reaches the caller and nothing is evicted.
func TestClient_CleanupFailedPod_SurfacesTheRefusal(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(failedControlledPod("web-abc-2", corev1.PodRunning))
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.CleanupFailedPod(ctx, "shop", "web-abc-2", "uid-web-abc-2"); err == nil || !strings.Contains(err.Error(), "not Failed") {
		t.Fatalf("want the refusal, got: %v", err)
	}
	for _, a := range clientset.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Errorf("a refused call must write nothing, saw %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// Already gone is a success, so a retry is safe.
func TestClient_CleanupFailedPod_AGonePodIsASuccess(t *testing.T) {
	ctx := context.Background()
	ts := startTestServer(t, "test-token", fake.NewSimpleClientset())
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.CleanupFailedPod(ctx, "shop", "web-abc-1", "uid-web-abc-1"); err != nil {
		t.Errorf("a gone pod must succeed, got %v", err)
	}
}

func TestClient_CleanupFailedPod_LeavesReplacementWithUnauditedUID(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(failedControlledPod("web-abc-1", corev1.PodFailed))
	ts := startTestServer(t, "test-token", clientset)
	client, err := mcpexecute.NewClient(ctx, ts.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CleanupFailedPod(ctx, "shop", "web-abc-1", "original-uid"); err != nil {
		t.Fatalf("the original pod is gone, got %v", err)
	}
	for _, action := range clientset.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("different pod UID must leave the new pod untouched, got %v", action)
		}
	}
}

func TestClient_CleanupFailedPod_LegacyServerRejectsUnauditedEviction(t *testing.T) {
	type legacyInput struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "legacy", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "cleanup_failed_pod"}, func(context.Context, *mcp.CallToolRequest, legacyInput) (*mcp.CallToolResult, cleanupFailedPodOutput, error) {
		t.Error("legacy executor should refuse the request before the eviction handler")
		return nil, cleanupFailedPodOutput{}, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil))
	defer ts.Close()
	client, err := mcpexecute.NewClient(context.Background(), ts.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CleanupFailedPod(context.Background(), "shop", "web-abc-1", "audited-uid"); err == nil {
		t.Fatal("legacy executor accepted an unsupported UID precondition")
	}
}
