// backend/cmd/mcp-execute-server/main.go
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"sre-platform/backend/internal/execute"
	"sre-platform/backend/internal/mcpauth"
	"sre-platform/backend/internal/settings"
)

type RestartPodInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's name"`
}

type RestartPodOutput struct {
	Status string `json:"status" jsonschema:"result of the restart, e.g. 'evicted'"`
}

type ScaleDeploymentInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's own name — the owning Deployment is resolved automatically"`
	Replicas  int32  `json:"replicas" jsonschema:"desired replica count, 1 to 100; one step may go up to at most max(2 x current, current + 2) and down to at least half of current, rounded up"`
}
type ScaleDeploymentOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type PatchResourcesInput struct {
	Namespace   string `json:"namespace" jsonschema:"the pod's namespace"`
	Name        string `json:"name" jsonschema:"the pod's own name — the owning Deployment is resolved automatically"`
	MemoryLimit string `json:"memory_limit,omitempty" jsonschema:"new memory limit, e.g. 512Mi (optional if cpu_limit set)"`
	CPULimit    string `json:"cpu_limit,omitempty" jsonschema:"new CPU limit, e.g. 500m (optional if memory_limit set)"`
}
type PatchResourcesOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type RollbackDeploymentInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's own name — the owning Deployment is resolved automatically"`
}
type RollbackDeploymentOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type RolloutRestartInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's own name — the owning Deployment is resolved automatically"`
}
type RolloutRestartOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type LoosenProbesInput struct {
	Namespace           string `json:"namespace" jsonschema:"the pod's namespace"`
	Name                string `json:"name" jsonschema:"the pod's own name — the owning Deployment is resolved automatically"`
	Probe               string `json:"probe" jsonschema:"which probe to relax: liveness, readiness or startup"`
	TimeoutSeconds      *int32 `json:"timeout_seconds,omitempty" jsonschema:"new timeoutSeconds, 1..30 (only ever raised)"`
	FailureThreshold    *int32 `json:"failure_threshold,omitempty" jsonschema:"new failureThreshold, 1..10 (only ever raised)"`
	InitialDelaySeconds *int32 `json:"initial_delay_seconds,omitempty" jsonschema:"new initialDelaySeconds, 0..300 (only ever raised)"`
	PeriodSeconds       *int32 `json:"period_seconds,omitempty" jsonschema:"new periodSeconds, 1..60 (only ever raised)"`
}
type LoosenProbesOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type SuspendCronJobInput struct {
	Namespace string `json:"namespace" jsonschema:"the Job's namespace"`
	Name      string `json:"name" jsonschema:"the failed Job's own name — the owning CronJob is resolved automatically"`
}
type SuspendCronJobOutput struct {
	Status      string `json:"status"`
	CronJobName string `json:"cronjob_name"`
}

type SetImagePullSecretInput struct {
	Namespace  string `json:"namespace" jsonschema:"the Deployment's namespace"`
	Deployment string `json:"deployment" jsonschema:"the Deployment's name"`
	SecretName string `json:"secret_name" jsonschema:"the pull secret to add; must already be used by a Pod or ServiceAccount in the namespace"`
}
type SetImagePullSecretOutput struct {
	Status         string `json:"status"`
	DeploymentName string `json:"deployment_name"`
}

type CleanupFailedPodInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the dead pod's own name"`
}
type CleanupFailedPodOutput struct {
	Status string `json:"status" jsonschema:"'cleaned_up' once the pod is evicted or already gone"`
}

func main() {
	// settings.Load() fails fast (os.Exit) if MCP_EXECUTE_TOKEN or any
	// other required var is missing — this process cannot reach
	// ListenAndServe below with incomplete config.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	s := settings.Load()

	restConfig, err := clientcmd.BuildConfigFromFlags("", s.Kubeconfig)
	if err != nil {
		slog.Error("building kubeconfig", "error", err)
		os.Exit(1)
	}
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		slog.Error("building clientset", "error", err)
		os.Exit(1)
	}
	executor := execute.NewExecutor(clientset)

	restartPod := func(ctx context.Context, req *mcp.CallToolRequest, input RestartPodInput) (*mcp.CallToolResult, RestartPodOutput, error) {
		if err := executor.RestartPod(ctx, input.Namespace, input.Name); err != nil {
			slog.Error("restart_pod failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, RestartPodOutput{}, err
		}
		slog.Info("restart_pod executed", "namespace", input.Namespace, "name", input.Name)
		return nil, RestartPodOutput{Status: "evicted"}, nil
	}

	scaleDeployment := func(ctx context.Context, req *mcp.CallToolRequest, input ScaleDeploymentInput) (*mcp.CallToolResult, ScaleDeploymentOutput, error) {
		deploymentName, err := executor.ScaleDeployment(ctx, input.Namespace, input.Name, input.Replicas)
		if err != nil {
			slog.Error("scale_deployment failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, ScaleDeploymentOutput{}, err
		}
		slog.Info("scale_deployment executed", "namespace", input.Namespace, "deployment", deploymentName, "replicas", input.Replicas)
		return nil, ScaleDeploymentOutput{Status: "scaled", DeploymentName: deploymentName}, nil
	}

	patchResources := func(ctx context.Context, req *mcp.CallToolRequest, input PatchResourcesInput) (*mcp.CallToolResult, PatchResourcesOutput, error) {
		deploymentName, err := executor.PatchResources(ctx, input.Namespace, input.Name, input.MemoryLimit, input.CPULimit)
		if err != nil {
			slog.Error("patch_resources failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, PatchResourcesOutput{}, err
		}
		slog.Info("patch_resources executed", "namespace", input.Namespace, "deployment", deploymentName)
		return nil, PatchResourcesOutput{Status: "patched", DeploymentName: deploymentName}, nil
	}

	rollbackDeployment := func(ctx context.Context, req *mcp.CallToolRequest, input RollbackDeploymentInput) (*mcp.CallToolResult, RollbackDeploymentOutput, error) {
		deploymentName, err := executor.RollbackDeployment(ctx, input.Namespace, input.Name)
		if err != nil {
			slog.Error("rollback_deployment failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, RollbackDeploymentOutput{}, err
		}
		slog.Info("rollback_deployment executed", "namespace", input.Namespace, "deployment", deploymentName)
		return nil, RollbackDeploymentOutput{Status: "rolled_back", DeploymentName: deploymentName}, nil
	}

	rolloutRestart := func(ctx context.Context, req *mcp.CallToolRequest, input RolloutRestartInput) (*mcp.CallToolResult, RolloutRestartOutput, error) {
		deploymentName, err := executor.RolloutRestart(ctx, input.Namespace, input.Name)
		if err != nil {
			slog.Error("rollout_restart failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, RolloutRestartOutput{}, err
		}
		slog.Info("rollout_restart executed", "namespace", input.Namespace, "deployment", deploymentName)
		return nil, RolloutRestartOutput{Status: "restarted", DeploymentName: deploymentName}, nil
	}

	loosenProbes := func(ctx context.Context, req *mcp.CallToolRequest, input LoosenProbesInput) (*mcp.CallToolResult, LoosenProbesOutput, error) {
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
			slog.Error("loosen_probes failed", "namespace", input.Namespace, "name", input.Name, "probe", input.Probe, "error", err)
			return nil, LoosenProbesOutput{}, err
		}
		slog.Info("loosen_probes executed", "namespace", input.Namespace, "deployment", deploymentName, "probe", input.Probe, "changes", changes)
		return nil, LoosenProbesOutput{Status: "loosened", DeploymentName: deploymentName}, nil
	}

	suspendCronJob := func(ctx context.Context, req *mcp.CallToolRequest, input SuspendCronJobInput) (*mcp.CallToolResult, SuspendCronJobOutput, error) {
		cronJobName, err := executor.SuspendCronJob(ctx, input.Namespace, input.Name)
		if err != nil {
			slog.Error("suspend_cronjob failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, SuspendCronJobOutput{}, err
		}
		slog.Info("suspend_cronjob executed", "namespace", input.Namespace, "job", input.Name, "cronjob", cronJobName)
		return nil, SuspendCronJobOutput{Status: "suspended", CronJobName: cronJobName}, nil
	}

	setImagePullSecret := func(ctx context.Context, req *mcp.CallToolRequest, input SetImagePullSecretInput) (*mcp.CallToolResult, SetImagePullSecretOutput, error) {
		if err := executor.SetImagePullSecret(ctx, input.Namespace, input.Deployment, input.SecretName); err != nil {
			slog.Error("set_image_pull_secret failed", "namespace", input.Namespace, "deployment", input.Deployment, "secret_name", input.SecretName, "error", err)
			return nil, SetImagePullSecretOutput{}, err
		}
		slog.Info("set_image_pull_secret executed", "namespace", input.Namespace, "deployment", input.Deployment, "secret_name", input.SecretName)
		return nil, SetImagePullSecretOutput{Status: "set", DeploymentName: input.Deployment}, nil
	}

	cleanupFailedPod := func(ctx context.Context, req *mcp.CallToolRequest, input CleanupFailedPodInput) (*mcp.CallToolResult, CleanupFailedPodOutput, error) {
		if err := executor.CleanupFailedPod(ctx, input.Namespace, input.Name); err != nil {
			slog.Error("cleanup_failed_pod failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, CleanupFailedPodOutput{}, err
		}
		slog.Info("cleanup_failed_pod executed", "namespace", input.Namespace, "name", input.Name)
		return nil, CleanupFailedPodOutput{Status: "cleaned_up"}, nil
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "sre-execute", Version: "v1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "restart_pod",
		Description: "Evicts a pod through the Eviction API so its owning controller recreates it and PodDisruptionBudgets are honoured. Idempotent — safe to call on an already-gone pod. Refuses a pod with no controller or owned by a DaemonSet, and never deletes when a PodDisruptionBudget blocks the eviction.",
	}, restartPod)
	mcp.AddTool(server, &mcp.Tool{Name: "scale_deployment", Description: "Resolves the pod's owning Deployment and sets its replica count. Refuses zero, more than 100, a scale-up beyond max(2 x current, current + 2), and a scale-down below half of current (rounded up)."}, scaleDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "patch_resources", Description: "Bumps memory/CPU limits on every container of the pod's owning Deployment."}, patchResources)
	mcp.AddTool(server, &mcp.Tool{Name: "rollback_deployment", Description: "Reverts the pod's owning Deployment to its immediately previous ReplicaSet revision."}, rollbackDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "rollout_restart", Description: "Restarts every pod of the pod's owning Deployment by stamping kubectl.kubernetes.io/restartedAt on its pod template. Refuses a paused Deployment or one with fewer than 2 replicas."}, rolloutRestart)
	mcp.AddTool(server, &mcp.Tool{Name: "loosen_probes", Description: "Raises timing fields (timeout_seconds, failure_threshold, initial_delay_seconds, period_seconds) of one probe (liveness, readiness or startup) on every container of the pod's owning Deployment that has it. Never lowers a value and never adds a probe; errors when nothing would change. Refuses a paused Deployment."}, loosenProbes)
	mcp.AddTool(server, &mcp.Tool{Name: "suspend_cronjob", Description: "Resolves the failed Job's owning CronJob and sets spec.suspend=true so it starts no new Jobs; touches no other field and no Job. Refuses a Job with no CronJob owner, and refuses unless the CronJob's 3 newest Jobs all failed. Already suspended is a no-op. It contains the failure, it does not fix it."}, suspendCronJob)
	mcp.AddTool(server, &mcp.Tool{Name: "set_image_pull_secret", Description: "Adds secret_name to the imagePullSecrets of the Deployment's pod template; never removes or reorders an entry and touches no other field. Refuses a name that is not a valid Secret name or that no Pod or ServiceAccount in the namespace already uses as a pull secret. Already present is a no-op. Never reads a Secret."}, setImagePullSecret)
	mcp.AddTool(server, &mcp.Tool{Name: "cleanup_failed_pod", Description: "Removes ONE pod object that is dead: its phase is Failed (for example after a node-pressure eviction) and it has a controller owner. Re-reads the pod first and refuses a pod that is not Failed, has no controller or is already being deleted; it goes through the Eviction API with a UID precondition so a new pod with the same name is never touched, and never falls back to a delete. Already gone is a no-op. Touches no other object."}, cleanupFailedPod)

	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return server
	}, nil)

	// /healthz is deliberately mounted outside the bearer-token wrapper — a
	// Kubernetes liveness/readiness probe has no way to present a token, and
	// this endpoint reports nothing about the cluster, only that the process
	// is up. Every other route stays behind RequireBearerToken.
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/", mcpauth.RequireBearerToken(s.MCPExecuteToken, handler))

	slog.Info("mcp-execute-server listening", "addr", s.MCPExecuteAddr)
	if err := http.ListenAndServe(s.MCPExecuteAddr, mux); err != nil {
		slog.Error("http server exited", "error", err)
		os.Exit(1)
	}
}
