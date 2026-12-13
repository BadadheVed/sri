// backend/internal/mcpexecute/client.go
package mcpexecute

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrOutcomeUnconfirmed means the executor might have applied the tool call.
var ErrOutcomeUnconfirmed = errors.New("MCP action outcome could not be confirmed")

type Client struct {
	mcpClient  *mcp.Client
	endpoint   string
	httpClient *http.Client

	mu         sync.Mutex
	session    *mcp.ClientSession
	connecting chan struct{}
}

type authRoundTripper struct {
	token string
	base  http.RoundTripper
}

type toolAttemptKey struct{}

type toolAttempt struct {
	posted  atomic.Bool
	missing atomic.Bool
}

func (rt authRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+rt.token)
	attempt, _ := req.Context().Value(toolAttemptKey{}).(*toolAttempt)
	// Follow-up GETs can lose the response stream's session after the tool
	// ran. Only the first POST represents dispatch of this specific tool call.
	dispatch := req.Method == http.MethodPost && attempt != nil && attempt.posted.CompareAndSwap(false, true)
	resp, err := rt.base.RoundTrip(req)
	if dispatch && err == nil && resp.StatusCode == http.StatusNotFound {
		attempt.missing.Store(true)
	}
	return resp, err
}

// NewClient connects to a running mcp-execute-server at endpoint,
// authenticating every request with token. The MCP handshake itself goes
// through the server's bearer-token check, so an invalid token fails here.
func NewClient(ctx context.Context, endpoint, token string) (*Client, error) {
	httpClient := &http.Client{Transport: authRoundTripper{token: token, base: http.DefaultTransport}}
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "sre-backend", Version: "v1.0.0"}, nil)

	c := &Client{mcpClient: mcpClient, endpoint: endpoint, httpClient: httpClient}
	session, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	c.session = session
	return c, nil
}

// connect performs one fresh MCP handshake and returns the resulting
// session. The client opens a new session after the previous one is retired.
func (c *Client) connect(ctx context.Context) (*mcp.ClientSession, error) {
	// This client only ever issues request/response tool calls
	// and never needs server-initiated pushes, so the standalone SSE stream
	// is disabled: by default the SDK keeps a long-lived GET connection open
	// for the life of the session, which would otherwise leak a connection
	// per Client and never resolve on its own.
	transport := &mcp.StreamableClientTransport{
		Endpoint:             c.endpoint,
		HTTPClient:           c.httpClient,
		DisableStandaloneSSE: true,
	}
	return c.mcpClient.Connect(ctx, transport, nil)
}

// callTool retries only when this tool POST was rejected for a missing
// session. A lost response can follow a successful mutation.
func (c *Client) callTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	params := &mcp.CallToolParams{Name: name, Arguments: args}
	var lastErr error
	for range 2 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session, err := c.currentSession(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: connect to MCP executor: %w", name, err)
		}
		attempt := new(toolAttempt)
		result, err := session.CallTool(context.WithValue(ctx, toolAttemptKey{}, attempt), params)
		if err == nil {
			if result == nil {
				return nil, fmt.Errorf("%w: %s returned no result", ErrOutcomeUnconfirmed, name)
			}
			if result.IsError {
				return nil, fmt.Errorf("%s: %s", name, toolErrorText(result))
			}
			return result, nil
		}
		lastErr = fmt.Errorf("%s: %w", name, err)
		if errors.Is(err, mcp.ErrSessionMissing) && attempt.missing.Load() {
			c.retireSession(session)
			continue
		}
		if attempt.posted.Load() {
			c.retireSession(session)
			return nil, fmt.Errorf("%w: %w", ErrOutcomeUnconfirmed, lastErr)
		}
		if errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, mcp.ErrSessionMissing) {
			c.retireSession(session)
		}
		return nil, lastErr
	}
	return nil, lastErr
}

func (c *Client) RestartPod(ctx context.Context, namespace, name string) error {
	_, err := c.callTool(ctx, "restart_pod", map[string]any{"namespace": namespace, "name": name})
	return err
}

func (c *Client) ScaleDeployment(ctx context.Context, namespace, podName string, replicas int32) (string, error) {
	result, err := c.callTool(ctx, "scale_deployment", map[string]any{"namespace": namespace, "name": podName, "replicas": replicas})
	if err != nil {
		return "", err
	}
	return deploymentNameFromResult(result)
}

func (c *Client) PatchResources(ctx context.Context, namespace, podName, memoryLimit, cpuLimit string) (string, error) {
	args := map[string]any{"namespace": namespace, "name": podName}
	if memoryLimit != "" {
		args["memory_limit"] = memoryLimit
	}
	if cpuLimit != "" {
		args["cpu_limit"] = cpuLimit
	}
	result, err := c.callTool(ctx, "patch_resources", args)
	if err != nil {
		return "", err
	}
	return deploymentNameFromResult(result)
}

func (c *Client) RollbackDeployment(ctx context.Context, namespace, podName string) (string, error) {
	result, err := c.callTool(ctx, "rollback_deployment", map[string]any{"namespace": namespace, "name": podName})
	if err != nil {
		return "", err
	}
	return deploymentNameFromResult(result)
}

func (c *Client) RolloutRestart(ctx context.Context, namespace, podName string) (string, error) {
	result, err := c.callTool(ctx, "rollout_restart", map[string]any{"namespace": namespace, "name": podName})
	if err != nil {
		return "", err
	}
	return deploymentNameFromResult(result)
}

// LoosenProbes sends only the fields present in changes, so an absent field is
// never mistaken for a zero.
func (c *Client) LoosenProbes(ctx context.Context, namespace, podName, probe string, changes map[string]int32) (string, error) {
	args := map[string]any{"namespace": namespace, "name": podName, "probe": probe}
	for key, v := range changes {
		args[key] = v
	}
	result, err := c.callTool(ctx, "loosen_probes", args)
	if err != nil {
		return "", err
	}
	return deploymentNameFromResult(result)
}

// SuspendCronJob sends the Job's name; the server resolves and suspends the
// owning CronJob and returns its name.
func (c *Client) SuspendCronJob(ctx context.Context, namespace, jobName string) (string, error) {
	result, err := c.callTool(ctx, "suspend_cronjob", map[string]any{"namespace": namespace, "name": jobName})
	if err != nil {
		return "", err
	}
	return stringFromResult(result, "cronjob_name")
}

// SetImagePullSecret sends the Deployment's name and the secret name the
// approver picked; the server checks the name against the namespace's
// candidates again before it patches.
func (c *Client) SetImagePullSecret(ctx context.Context, namespace, deployment, secretName string) error {
	_, err := c.callTool(ctx, "set_image_pull_secret", map[string]any{"namespace": namespace, "deployment": deployment, "secret_name": secretName})
	return err
}

// CleanupFailedPod asks the server to remove the audited pod through the Eviction
// API: it re-checks that the pod is Failed, has a controller and is the same
// pod (UID) before it evicts.
// A pod already gone is a success.
func (c *Client) CleanupFailedPod(ctx context.Context, namespace, podName, expectedUID string) error {
	_, err := c.callTool(ctx, "cleanup_failed_pod", map[string]any{"namespace": namespace, "name": podName, "expected_uid": expectedUID})
	return err
}

// deploymentNameFromResult extracts "deployment_name" out of a successful
// CallToolResult's StructuredContent. Verified against the pinned SDK
// (github.com/modelcontextprotocol/go-sdk v1.6.1, mcp/server.go +
// mcp/protocol.go): a ToolHandlerFor's typed Out value is marshaled
// server-side into StructuredContent as a json.RawMessage, and
// CallToolResult has no custom UnmarshalJSON for that field (only for the
// Content interface slice) — so on the client it decodes via plain
// encoding/json into an `any`, which for a JSON object is always
// map[string]any.
func deploymentNameFromResult(result *mcp.CallToolResult) (string, error) {
	return stringFromResult(result, "deployment_name")
}

// stringFromResult extracts a non-empty string field out of a successful
// CallToolResult's StructuredContent (see deploymentNameFromResult).
func stringFromResult(result *mcp.CallToolResult, key string) (string, error) {
	sc, ok := result.StructuredContent.(map[string]any)
	if !ok {
		return "", fmt.Errorf("%w: tool result missing structured content", ErrOutcomeUnconfirmed)
	}
	name, ok := sc[key].(string)
	if !ok || name == "" {
		return "", fmt.Errorf("%w: tool result missing %s", ErrOutcomeUnconfirmed, key)
	}
	return name, nil
}

func (c *Client) currentSession(ctx context.Context) (*mcp.ClientSession, error) {
	for {
		c.mu.Lock()
		if session := c.session; session != nil {
			c.mu.Unlock()
			return session, nil
		}
		if ready := c.connecting; ready != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ready:
			}
			continue
		}
		ready := make(chan struct{})
		c.connecting = ready
		c.mu.Unlock()

		session, err := c.connect(ctx)
		c.mu.Lock()
		c.session = session
		c.connecting = nil
		close(ready)
		c.mu.Unlock()
		return session, err
	}
}

func (c *Client) retireSession(session *mcp.ClientSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == session {
		c.session = nil
		// SDK Close waits for outstanding calls. Let them finish without
		// holding up the caller or shutting down a newer session.
		go func() { _ = session.Close() }()
	}
}

// toolErrorText extracts a human-readable message from a failed
// CallToolResult's content, which the SDK populates with the tool handler's
// error text.
func toolErrorText(result *mcp.CallToolResult) string {
	var parts []string
	for _, c := range result.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	if len(parts) == 0 {
		return "tool call failed"
	}
	return strings.Join(parts, "; ")
}
