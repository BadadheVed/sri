// backend/cmd/mcp-readonly-server/main.go
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"sre-platform/backend/internal/introspect"
	"sre-platform/backend/internal/mcpauth"
	"sre-platform/backend/internal/settings"
)

type GetPodLogsInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's name"`
	Container string `json:"container,omitempty" jsonschema:"container name from describe_pod; specify the affected container for a multi-container pod"`
	TailLines int64  `json:"tail_lines,omitempty" jsonschema:"how many lines from the end of the log to return: default 50, at most 100; ask for 50 or fewer"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"true to read the previous container instance (the one that crashed) instead of the running one; use it for crash loops"`
}
type GetPodLogsOutput struct {
	Logs string `json:"logs"`
}

type GetPodEventsInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's name"`
}
type GetPodEventsOutput struct {
	Events []introspect.EventSummary `json:"events"`
}

type DescribePodInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's name"`
}
type DescribePodOutput struct {
	Summary introspect.PodSummary `json:"summary"`
}

type DescribeDeploymentInput struct {
	Namespace string `json:"namespace" jsonschema:"the pod's namespace"`
	Name      string `json:"name" jsonschema:"the pod's own name — the owning Deployment is resolved automatically"`
}
type DescribeDeploymentOutput struct {
	Summary introspect.DeploymentSummary `json:"summary"`
}

type DescribeCronJobInput struct {
	Namespace string `json:"namespace" jsonschema:"the namespace of the CronJob or Job"`
	Name      string `json:"name" jsonschema:"the CronJob's name, or the name of one of its Jobs (it is resolved to the owning CronJob)"`
}
type ListPullSecretCandidatesInput struct {
	Namespace  string `json:"namespace" jsonschema:"the namespace to look in"`
	Deployment string `json:"deployment,omitempty" jsonschema:"optional: a Deployment's name; names already on its pod template are left out and listed separately"`
}

type DescribeCronJobOutput struct {
	Summary introspect.CronJobSummary `json:"summary"`
}

// The cluster-state tools take no secrets and return compact, capped lists —
// see introspect/cluster.go for exactly which fields leave the process.
type NoInput struct{}

type ListNamespacesOutput struct {
	Namespaces []introspect.NamespaceSummary `json:"namespaces"`
}

type ListPodsInput struct {
	Namespace     string `json:"namespace,omitempty" jsonschema:"only pods in this namespace; omit to list every namespace"`
	UnhealthyOnly bool   `json:"unhealthy_only,omitempty" jsonschema:"true to return only pods that are not Running and fully ready (crash-looping, pending, failed, not ready); default false"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum pods to return, default 100, hard maximum 200; unhealthy pods always come first"`
}

type ListDeploymentsInput struct {
	Namespace     string `json:"namespace,omitempty" jsonschema:"only deployments in this namespace; omit to list every namespace"`
	UnhealthyOnly bool   `json:"unhealthy_only,omitempty" jsonschema:"true to return only deployments with fewer ready replicas than desired; default false"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum deployments to return, default 100, hard maximum 200; unhealthy deployments always come first"`
}

func main() {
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

	getPodLogs := func(ctx context.Context, req *mcp.CallToolRequest, input GetPodLogsInput) (*mcp.CallToolResult, GetPodLogsOutput, error) {
		logs, err := introspect.GetPodLogs(ctx, clientset, input.Namespace, input.Name, input.Container, input.TailLines, input.Previous)
		if err != nil {
			slog.Error("get_pod_logs failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, GetPodLogsOutput{}, err
		}
		return nil, GetPodLogsOutput{Logs: logs}, nil
	}
	getPodEvents := func(ctx context.Context, req *mcp.CallToolRequest, input GetPodEventsInput) (*mcp.CallToolResult, GetPodEventsOutput, error) {
		events, err := introspect.GetPodEvents(ctx, clientset, input.Namespace, input.Name)
		if err != nil {
			slog.Error("get_pod_events failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, GetPodEventsOutput{}, err
		}
		return nil, GetPodEventsOutput{Events: events}, nil
	}
	describePod := func(ctx context.Context, req *mcp.CallToolRequest, input DescribePodInput) (*mcp.CallToolResult, DescribePodOutput, error) {
		summary, err := introspect.DescribePod(ctx, clientset, input.Namespace, input.Name)
		if err != nil {
			slog.Error("describe_pod failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, DescribePodOutput{}, err
		}
		return nil, DescribePodOutput{Summary: summary}, nil
	}
	describeDeployment := func(ctx context.Context, req *mcp.CallToolRequest, input DescribeDeploymentInput) (*mcp.CallToolResult, DescribeDeploymentOutput, error) {
		summary, err := introspect.DescribeDeployment(ctx, clientset, input.Namespace, input.Name)
		if err != nil {
			slog.Error("describe_deployment failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, DescribeDeploymentOutput{}, err
		}
		return nil, DescribeDeploymentOutput{Summary: summary}, nil
	}

	describeCronJob := func(ctx context.Context, req *mcp.CallToolRequest, input DescribeCronJobInput) (*mcp.CallToolResult, DescribeCronJobOutput, error) {
		summary, err := introspect.DescribeCronJob(ctx, clientset, input.Namespace, input.Name)
		if err != nil {
			slog.Error("describe_cronjob failed", "namespace", input.Namespace, "name", input.Name, "error", err)
			return nil, DescribeCronJobOutput{}, err
		}
		return nil, DescribeCronJobOutput{Summary: summary}, nil
	}

	listPullSecretCandidates := func(ctx context.Context, req *mcp.CallToolRequest, input ListPullSecretCandidatesInput) (*mcp.CallToolResult, introspect.PullSecretCandidates, error) {
		out, err := introspect.ListPullSecretCandidates(ctx, clientset, input.Namespace, input.Deployment)
		if err != nil {
			slog.Error("list_pull_secret_candidates failed", "namespace", input.Namespace, "deployment", input.Deployment, "error", err)
			return nil, introspect.PullSecretCandidates{}, err
		}
		return nil, out, nil
	}

	clusterOverview := func(ctx context.Context, req *mcp.CallToolRequest, input NoInput) (*mcp.CallToolResult, introspect.Overview, error) {
		overview, err := introspect.ClusterOverview(ctx, clientset)
		if err != nil {
			slog.Error("cluster_overview failed", "error", err)
			return nil, introspect.Overview{}, err
		}
		if len(overview.Errors) > 0 {
			slog.Warn("cluster_overview could not read some sections", "errors", overview.Errors)
		}
		return nil, overview, nil
	}
	listNamespaces := func(ctx context.Context, req *mcp.CallToolRequest, input NoInput) (*mcp.CallToolResult, ListNamespacesOutput, error) {
		namespaces, err := introspect.ListNamespaces(ctx, clientset)
		if err != nil {
			slog.Error("list_namespaces failed", "error", err)
			return nil, ListNamespacesOutput{}, err
		}
		return nil, ListNamespacesOutput{Namespaces: namespaces}, nil
	}
	listPods := func(ctx context.Context, req *mcp.CallToolRequest, input ListPodsInput) (*mcp.CallToolResult, introspect.PodList, error) {
		pods, err := introspect.ListPods(ctx, clientset, input.Namespace, input.UnhealthyOnly, input.Limit)
		if err != nil {
			slog.Error("list_pods failed", "namespace", input.Namespace, "error", err)
			return nil, introspect.PodList{}, err
		}
		return nil, pods, nil
	}
	listDeployments := func(ctx context.Context, req *mcp.CallToolRequest, input ListDeploymentsInput) (*mcp.CallToolResult, introspect.DeploymentList, error) {
		deployments, err := introspect.ListDeployments(ctx, clientset, input.Namespace, input.UnhealthyOnly, input.Limit)
		if err != nil {
			slog.Error("list_deployments failed", "namespace", input.Namespace, "error", err)
			return nil, introspect.DeploymentList{}, err
		}
		return nil, deployments, nil
	}
	listNodes := func(ctx context.Context, req *mcp.CallToolRequest, input NoInput) (*mcp.CallToolResult, introspect.NodeList, error) {
		nodes, err := introspect.ListNodes(ctx, clientset)
		if err != nil {
			slog.Error("list_nodes failed", "error", err)
			return nil, introspect.NodeList{}, err
		}
		return nil, nodes, nil
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "sre-readonly", Version: "v1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "get_pod_logs", Description: "Returns the tail of a pod's container logs: at most 100 lines (default 50), read from at most 256 KiB of log. Lines over 300 characters are cut, runs of identical lines are collapsed to 'line  (x N)', and a first line '[showing last N of M lines; K lines shortened]' says when the view is partial, and a first line saying the read stopped at 256 KiB means the newest lines may be missing. Set previous=true to read the instance that crashed, which is where a crash loop's evidence is. Read-only."}, getPodLogs)
	mcp.AddTool(server, &mcp.Tool{Name: "get_pod_events", Description: "Returns the newest 20 Kubernetes Events involving a pod, newest first, each message cut to 300 characters. Results are capped. Read-only."}, getPodEvents)
	mcp.AddTool(server, &mcp.Tool{Name: "describe_pod", Description: "Returns a compact status summary of a pod: phase, container states, restart counts. Read-only."}, describePod)
	mcp.AddTool(server, &mcp.Tool{Name: "describe_deployment", Description: "Resolves the pod's owning Deployment and returns its rollout state (current image, replica counts, current revision) plus the previous revision's image if one exists — use this to tell apart 'a recent rollout broke this' from 'this never worked'. Read-only."}, describeDeployment)
	mcp.AddTool(server, &mcp.Tool{Name: "describe_cronjob", Description: "Takes a CronJob's name or the name of one of its Jobs (resolved to the owning CronJob) and returns its schedule, whether it is suspended, its concurrency policy, how many Jobs it owns, and its newest 5 Jobs, newest first, each with status (failed, succeeded, active or pending), start time and, for a failed Job, the reason and message of its Failed condition (cut to 500 characters). Use it to see whether a CronJob's last runs keep failing for the same reason. Read-only."}, describeCronJob)
	mcp.AddTool(server, &mcp.Tool{Name: "list_pull_secret_candidates", Description: "Lists the NAMES of image pull secrets that Pods and ServiceAccounts in a namespace already use (at most 25, sorted), never a Secret's contents: SAGE cannot read Secrets. With deployment set, names already on that Deployment's pod template are left out of candidates and listed in already_on_deployment. These are the only names set_image_pull_secret can add, and a human picks one in Slack. An empty list means no pull secret exists in the namespace that SAGE can see. Read-only."}, listPullSecretCandidates)

	mcp.AddTool(server, &mcp.Tool{Name: "cluster_overview", Description: "START HERE for 'what is the state of my cluster?'. One cheap digest of the whole cluster: nodes ready/total, namespace count, pod counts by phase and how many are unhealthy, deployment counts healthy/unhealthy, plus the 20 worst pods (with a status such as CrashLoopBackOff, ImagePullBackOff, OOMKilled, Unschedulable, NotReady) and the 10 worst deployments, by real name and namespace. 'partial' is true only on a cluster too large to count in full. 'errors', when present, names each part that could not be read (for example nodes); that part's numbers are then 0 meaning unknown, so say it could not be checked. Follow up with list_pods or list_deployments for detail. Read-only."}, clusterOverview)
	mcp.AddTool(server, &mcp.Tool{Name: "list_namespaces", Description: "Lists namespaces (alphabetical, at most 200) with their phase (Active or Terminating) and pod count. Use it to learn the real namespace names before asking about a namespace. Read-only."}, listNamespaces)
	mcp.AddTool(server, &mcp.Tool{Name: "list_pods", Description: "Lists pods, optionally in one namespace, unhealthy ones first, then by namespace and name. Each item has namespace, name, phase, ready (ready containers/containers), restarts, status (the reason it is unhealthy, e.g. CrashLoopBackOff, ImagePullBackOff, OOMKilled, Unschedulable, Evicted, NotReady; or Running/Completed/Terminating), node, age and, when the kubelet or scheduler gave one, a short message. 'total' counts the matching pods and 'truncated' is true when more matched than were returned: narrow by namespace or set unhealthy_only. For the logs or events of one pod use get_pod_logs or get_pod_events. Read-only."}, listPods)
	mcp.AddTool(server, &mcp.Tool{Name: "list_deployments", Description: "Lists deployments, optionally in one namespace, unhealthy ones (fewer ready replicas than desired) first, then by namespace and name. Each item has namespace, name, ready (ready/desired replicas), up_to_date, available, images and age. 'total' counts the matching deployments and 'truncated' is true when more matched than were returned. For one deployment's rollout history use describe_deployment. Read-only."}, listDeployments)
	mcp.AddTool(server, &mcp.Tool{Name: "list_nodes", Description: "Lists nodes (at most 200), not-ready or under-pressure nodes first. Each item has name, ready (the Ready condition: True, False or Unknown), roles, kubelet_version, pressure (any of MemoryPressure, DiskPressure, PIDPressure that is currently true) and allocatable_cpu / allocatable_memory. Read-only."}, listNodes)

	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return server
	}, nil)

	// /healthz stays outside the bearer-token wrapper, same reasoning as
	// mcp-execute-server: a kubelet probe can't present a token, and this
	// endpoint reveals nothing about the cluster.
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/", mcpauth.RequireBearerToken(s.MCPReadonlyToken, handler))

	slog.Info("mcp-readonly-server listening", "addr", s.MCPReadonlyAddr)
	if err := http.ListenAndServe(s.MCPReadonlyAddr, mux); err != nil {
		slog.Error("http server exited", "error", err)
		os.Exit(1)
	}
}
