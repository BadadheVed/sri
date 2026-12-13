# SAGE Helm Chart

## One-command local deploy

```bash
make up                 # or: deploy/up.sh, or double-click deploy/deploy.command in Finder
```

`deploy/up.sh` deploys SAGE to a local kind cluster in one go: checks the tools
(Docker running, `kind`, `kubectl`, `helm`, `node`/`npm`, `openssl`, `curl`),
creates the kind cluster `sage` (1 control-plane + 2 workers), builds the
`sage-backend`, `sage-mcp-readonly-server`, `sage-mcp-execute-server` and
`sage-ai` images (`:local`, host platform) and loads them into it, runs
`helm upgrade --install sage helm -n sage --kube-context kind-sage` (no `--wait`:
the migration job is a post-install hook) and waits for each rollout,
deploys the demo app from `dummy_app/` when that folder exists, then starts the
backend port-forward (`localhost:8080`), the demo port-forward
(`localhost:8081`) and the web app (`http://localhost:3000`) in the background.

> **Warning: cleanup.** Every run (without `--keep-cluster`) first **deletes the
> kind cluster `sage` and everything in it** (its database, incidents, users and
> stored settings), and stops the port-forwards and web app a previous run
> started. It never touches another cluster, kube context or Docker container,
> and every command passes `--context kind-sage` / `--kube-context kind-sage`.
> Your current kubectl context is left as it was.

Flags: `--keep-cluster` (reuse the cluster, rebuild the images, upgrade the
release, restart SAGE's pods; also `make up-keep`), `--no-web` (no
port-forwards, no web app), `--dry-run` (print the commands, change nothing),
`-h`.

Values are layered as `-f helm/values.yaml`, then a secrets file, then the
tracked `deploy/values.local.yaml` (local images with `pullPolicy: Never`,
kind's `standard` StorageClass, `auth.allowedOrigins: [http://localhost:3000]`,
`auth.cookieSecure: false`, Beyla on for namespace `dummy`). The secrets file is
`helm/values.secret.yaml` when it exists (passed to Helm as-is). Otherwise the
script generates `deploy/.run/values.generated.yaml` with random tokens, dummy
Slack values and `LLM_API_KEY` (plus optional `LLM_PROVIDER`, `LLM_MODEL`;
default `anthropic` / `claude-sonnet-4-5`) from your environment. Without
`LLM_API_KEY` it deploys a placeholder key and diagnosis fails until you add a
real key on the Settings page. The settings encryption key and runtime-config
token are generated once into `deploy/.run/local-secrets.env` (chmod 600) and
reused, so `--keep-cluster` keeps stored settings readable. `deploy/.run/` is
gitignored and also holds the PID and log files.

Sign in: the script ends by printing the first-run setup token from the
backend log. Open `http://localhost:3000/sign-up`, paste the token and create
the first admin.

Stop: `make down` / `deploy/down.sh` stops the background processes and
deletes the kind cluster `sage`; `deploy/down.sh --keep-cluster` stops only the
processes.

## Langfuse (prompt management) prerequisite

`langfuse.enabled` (default `false`) makes `ai/` fetch its investigation
prompt from [Langfuse](https://langfuse.com) instead of using a local
fallback — see `ai/ai/prompts.py`. Not installed by this chart (real
infrastructure — Langfuse's self-hosted stack bundles its own
Postgres+ClickHouse+Redis, and its Helm chart v2.0.0+ requires a
pre-installed ClickHouse Kubernetes Operator and cert-manager, a real
cluster-scoped prerequisite):

1. Deploy self-hosted Langfuse (re-verify against
   [langfuse/langfuse-k8s](https://github.com/langfuse/langfuse-k8s) at
   execution time — chart major versions change prerequisites):
   ```bash
   helm repo add langfuse https://langfuse.github.io/langfuse-k8s
   helm repo update
   helm install langfuse langfuse/langfuse -n langfuse --create-namespace
   ```
2. Once Langfuse is reachable, seed the investigation prompt:
   ```bash
   LANGFUSE_ENABLED=true LANGFUSE_HOST=<url> \
   LANGFUSE_PUBLIC_KEY=<key> LANGFUSE_SECRET_KEY=<secret> \
   python -m ai.seed_prompt
   ```
3. Deploy SAGE with Langfuse enabled:
   ```bash
   helm upgrade sage ./helm -n sage -f helm/values.secret.yaml \
     --set langfuse.enabled=true \
     --set langfuse.host=<your-langfuse-url> \
     --set langfusePublicKey=<your-public-key> \
     --set langfuseSecretKey=<your-secret-key>
   ```

## Incident consumer delivery limit

`SAGE_INCIDENTS` retains messages for up to 24 hours and caps the stream at
512 MiB on the default 1 GiB JetStream volume. When full, it rejects new
publishes so the backend can retry and record a failed dispatch. Messages
past the age limit expire regardless of acknowledgment, including exhausted
deliveries and messages that remain pending during a long outage. The
backend applies these limits to the existing stream on startup.

`ai/` pulls pending incidents from the `SAGE_INCIDENTS` JetStream stream through
the durable consumer `ai-diagnosis-worker`, and a message that keeps failing is
delivered at most 5 times (`max_deliver`; an invalid message is dropped at once).
`ai/` sets this only when it creates the consumer, so an install that already has
it keeps its old settings. To apply the limit, run `nats consumer rm SAGE_INCIDENTS
ai-diagnosis-worker` once and restart the `ai` pod. The new consumer starts from the
oldest message still stored in the stream, so `ai/` diagnoses those incidents again;
the backend ignores the duplicates, but the model calls cost tokens.

`ai/` also gives the diagnosis callback `CALLBACK_TIMEOUT_SECONDS` to get its
answer, because the backend replies only after the fix has run and been verified
(`timeouts.verifySeconds`, default 60). The chart sets it to `timeouts.verifySeconds`
plus 70 (130 by default), so raising the verify wait raises it too.

### Diagnosis latency

`diagnosis_timing` logs one record for each valid delivery. Compare p95 of
`queue_wait_ms + worker_wait_ms` for first deliveries, plus `diagnosis_ms`
and `callback_ms`, under a similar incident rate. Redeliveries report
`stream_age_ms` instead of queue wait because the stream timestamp also
includes previous attempts. `diagnosis_agent_timing` reports model and tool
call counts and durations when the model runs. Tool durations are summed,
so parallel tool calls can add up to more than their wall-clock time.

If queue wait dominates, try `ai.diagnosisConcurrency=2` against the default
of 1. Outside Helm, set `DIAGNOSIS_CONCURRENCY` (1 to 8). Diagnoses with the
same `group_key` run one at a time in delivery order inside the process,
including their callbacks. A failed delivery can return later for retry.
Use a single AI process with concurrency enabled. Helm requires one replica
and uses a Recreate rollout for that setting, so there is a brief interruption
while the AI pod is replaced. JetStream holds queued incidents during it.

## Beyla (live cluster topology)

Optional, off by default (`beyla.enabled=false`). When enabled the chart
deploys Grafana Beyla as a DaemonSet (label `app.kubernetes.io/name=beyla`)
and sets `BEYLA_ENABLED`, `BEYLA_POD_SELECTOR`, `BEYLA_PORT`,
`BEYLA_NAMESPACE` and `METRICS_POLL_INTERVAL_SECONDS` on the backend.

- Beyla is eBPF-based: the DaemonSet runs `privileged` with `hostPID: true`
  and a read-only ClusterRole (pods, services, nodes, namespaces,
  replicasets). Only enable it on clusters where you accept that.
- `beyla.namespaces` limits instrumentation (empty = all namespaces). Entries
  are Beyla 2.x glob patterns (e.g. `shop`, `team-*`), each rendered as its own
  `discovery.instrument` entry; empty renders `k8s_namespace: "*"`.
- Only the `application` Prometheus feature is exported (what the backend
  reads): HTTP server histograms for `/ws/metrics`, and
  `http_client_request_duration_seconds` counts, from which the topology
  edges are derived (Beyla 3.x does not emit `traces_service_graph_*` here).
- The live topology stream `/ws/topology` is available to signed-in browsers
  through single-use tickets (`POST /api/topology/ticket`); the browser's origin
  must be in `auth.allowedOrigins`. `topologyWsToken` (or `TOPOLOGY_WS_TOKEN`
  in `secrets.existingSecret`) only enables the legacy `?token=` login for
  scripts. It has no default; when empty that legacy login is disabled. Never
  reuse `mcpReadonlyToken` for it.
- EKS Auto Mode caveat: nodes are AWS-managed with a locked-down OS, and
  privileged/hostPID workloads may be rejected or unable to load eBPF
  programs. Verify on a test cluster first; managed-node-group EKS works.

```bash
helm upgrade sage ./helm -n sage -f helm/values.secret.yaml --set beyla.enabled=true \
  --set topologyWsToken=<random-token>
```

## Product web app settings

The backend serves the web app's API (sign-in, clusters, incidents, settings).
The chart does not deploy the web app itself; these values configure the
backend side. All are optional and secure by default (see `values.yaml`):

| Value | Env var | Purpose |
| --- | --- | --- |
| `auth.allowedOrigins` | `ALLOWED_ORIGINS` | Web app origin(s) for the CSRF check and `/ws/topology`. Empty rejects all browser requests. |
| `auth.allowSignup` | `AUTH_ALLOW_SIGNUP` | Open sign-up (as viewer) after the first admin exists. |
| `auth.cookieSecure` | `COOKIE_SECURE` | Secure session cookie; `false` only for plain-HTTP testing. |
| `auth.setupToken` | `SETUP_TOKEN` (secret) | Token for the first admin; empty = generated and logged once. |
| `settingsEncryptionKey` | `SETTINGS_ENCRYPTION_KEY` (secret) | Enables saving credentials from the Settings page. |
| `runtimeConfigToken` | `RUNTIME_CONFIG_TOKEN` (secret) | Lets `ai/` read stored LLM settings from the backend. |
| `clusterName` | `CLUSTER_NAME` | Name of the in-cluster row. |
| `approvalTtl` | `APPROVAL_TTL` | How long a Slack approval stays decidable (Go duration, 1m to 168h, default 24h). Approvals are stored in Postgres and survive a restart. |
| `trustedProxyCidrs` | `TRUSTED_PROXY_CIDRS` | Proxies whose `X-Forwarded-For` is trusted for rate limiting. |
| `oauth.*` | `OAUTH_*` | GitHub/Google sign-in; callback is `<redirectBase>/api/auth/oauth/<provider>/callback`. |

First admin: `kubectl logs deploy/<release>-backend -n <ns> | grep "setup token"`.

With `secrets.existingSecret`, put the secret-marked keys above in that Secret
(each is used only if present) and restart the backend, `ai` and MCP server pods
when you change it.

No pod gets the whole Secret. Each Deployment lists, through explicit
`secretKeyRef` entries, only the keys its process reads, and the key names are
unchanged, so `secrets.existingSecret` works as before:

| Pod | Required keys | Optional keys (skipped when absent) |
| --- | --- | --- |
| `backend` | `DATABASE_URL`, `SLACK_BOT_TOKEN`, `SLACK_SIGNING_SECRET`, `MCP_EXECUTE_TOKEN`, `MCP_READONLY_TOKEN`, `DIAGNOSIS_CALLBACK_TOKEN` | `SETTINGS_ENCRYPTION_KEY`, `SETUP_TOKEN`, `RUNTIME_CONFIG_TOKEN`, `TOPOLOGY_WS_TOKEN`, `OAUTH_GITHUB_CLIENT_SECRET`, `OAUTH_GOOGLE_CLIENT_SECRET`, and (presence only, for the Settings page) `LLM_API_KEY` and, when `langfuse.enabled`, `LANGFUSE_SECRET_KEY` |
| `ai` | `DIAGNOSIS_CALLBACK_TOKEN`, `MCP_READONLY_TOKEN`, `LLM_API_KEY` | `RUNTIME_CONFIG_TOKEN`, and when `langfuse.enabled` `LANGFUSE_SECRET_KEY` |
| `mcp-readonly-server` | `MCP_READONLY_TOKEN` | none |
| `mcp-execute-server` | `MCP_EXECUTE_TOKEN` | none |

The chart sets an optional backend key only when its value is set (or when
`secrets.existingSecret` is used, since the chart cannot know what that Secret
holds). `DATABASE_URL`, `SETTINGS_ENCRYPTION_KEY`, `SETUP_TOKEN`, the OAuth
secrets and the Slack credentials stay backend-only; the MCP servers never see
each other's token. The two MCP servers share the backend's `settings.Load()`,
which exits unless `DATABASE_URL`, the Slack keys and the other tokens are
non-empty even though those binaries never use them, so they receive the inert
literal `unused-by-this-component` for those names instead of the real values.

External agent clusters call `POST /api/agent/v1/heartbeat` on the backend. The
chart's Ingress does not expose it (it routes only `/slack`, and optionally the
topology WebSocket); publishing that path to agents is a separate route you add.
