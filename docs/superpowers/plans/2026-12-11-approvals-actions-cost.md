# Durable approvals, new actions, cost hardening (plus the PR #2 review loop)

> For agentic workers: use superpowers:subagent-driven-development. One implementer at a time, TDD, a task review after each.
> Nothing is committed or pushed until the owner says so.

**Goal:** make approvals survive a restart and stop double clicks from lying, let the AI fix three more failure classes, and cap
and measure AI spend (chat included). Before that, close the findings from an Opus review of PR #2 in a review-fix loop.

**Architecture:** persist the parked approval in Postgres and make the decision a single atomic claim; add event-based detectors
(no new informer) plus three catalog actions that follow the `sage-dev` checklist; count chat tokens in the existing `UsageMeter`
and add prompt caching through `create_react_agent`'s `pre_model_hook`.

**Tech:** Go (chi, pgx, client-go, MCP go-sdk), Python `ai/` (LangGraph, langchain-anthropic 1.7.2), Next.js 16, Helm.

## Global constraints
- Model use: Opus ONLY for the PR review loop (the owner asked). Implementers: sonnet. Small reviews and mechanical edits: haiku.
- Every new action follows `.claude/skills/sage-dev/SKILL.md` "Adding a remediation action: checklist".
- New store behaviour goes in a NEW interface added to `store.Full`, never into `store.Store` (existing fakes must keep compiling).
- Every migration is idempotent (the Helm Job re-runs on upgrade); copy it to `helm/files/migrations/` (a parity test exists).
- Safety floor (`delete_pvc`, `scale_to_zero`, `delete_node`) is untouched. A new action is OFF for installs that already saved a
  permissions row until an admin ticks it.
- Known failing test, never touched: `TestMetricsHub_SlowClientDoesNotBlockOthers` under `-race`.
- Honest limits stay in the UI copy and in `sage-dev`: say what is advisory, enforced, or not built.

---

## Phase 0: PR #2 review loop (runs first, because it touches the same files)

PR #2 is `feature` -> `main`: 410 files, +64,687 lines (GitHub's diff API refuses it, so review runs on local git).
Brief: `.superpowers/sdd/pr2-review/brief.md`. Reviewer: one Opus agent, read-only.

Loop, at most 3 rounds:
1. Opus reviews and writes `roundN-findings.md` (Critical / Important / Minor, each with a traced scenario, plus "Doubts").
2. I triage every finding myself by reading the code: confirmed, rejected (with the reason), or a doubt for the owner.
3. Confirmed Critical and Important findings are fixed with a failing test first (sonnet implementer, or me for a one-liner).
   Doubts are batched and asked in one question to the owner; the answer is recorded as a ruling.
4. The same Opus agent re-reviews the fix diff and the areas it had not yet reached (SendMessage, so it keeps context).
5. Stop when a round has no Critical or Important finding, or after round 3 (anything left is listed, not hidden).
Fixes stay in the working tree. I commit and push to `feature` (which updates PR #2) only when the owner says so.

---

## Scope 1: durable approvals and the double-click fix  (tasks D1-D4)

Today (`reconcile.go`): a posted approval is parked in an in-memory map (`approvals`, 24 h TTL). A backend restart loses it, so the
click ends in `approval_context_lost` and nothing runs. Separately, `InteractionHandler` inserts an `approvals` row for EVERY click, so
Approve then Deny runs the action and then audits `approval_denied` with no incident.

**D1 store + migration** (`backend/migrations/0005_pending_approvals.sql` + helm copy, `store/approvals.go`, `postgres_approvals.go`,
`memory_approvals.go`, add `ApprovalStore` to `store.Full`)
- Table `pending_approvals(action_id UUID PK -> remediation_actions, incident_id UUID -> incidents, context JSONB, state
  pending|approved|denied|expired, decided_by, decided_at, created_at, expires_at)`. `context` = `correlate.Incident` + `analyze.Diagnosis`
  (size-capped; `Signal.Raw` truncated).
- `ParkApproval(ctx, actionID, incidentID, ctxJSON, expiresAt)`.
- `DecideApproval(ctx, actionID, decidedBy, decision, now) (ParkedApproval, DecideResult, error)`: ONE statement
  `UPDATE ... SET state=$d, decided_by, decided_at WHERE action_id=$1 AND state='pending' AND expires_at > $now RETURNING ...`; in the
  same transaction insert the `approvals` row, only for the winner. No row updated -> classify by reading the row:
  `already_decided` (returns who and what), `expired`, `not_found`.
- `ExpireStale(ctx, now) (int, error)` run lazily on decide and by a small janitor.
- Tests: one shared contract suite (Memory always, Postgres when `DATABASE_URL` is set): park/decide once, 20 concurrent decides give
  exactly one winner, expired, unknown, exactly one `approvals` row per action, re-running the migration is a no-op.
  Also run it once against a real Postgres (docker compose) - this also closes the open "WriteAudit nullIfEmpty never ran on Postgres" item.

**D2 reconciler** (`reconcile.go`): replace the in-memory `approvals` map, `parkApproval`, `takeApproval`, `ApprovalContextTTL` with
the store calls. `ResumeAfterDecision` becomes: claim -> if lost (`already_decided`) audit `approval_duplicate_ignored` and do nothing
(no `approval_denied`); if won and denied audit `approval_denied`; if won and approved run the existing policy-recheck then execute.
TTL moves to config `APPROVAL_TTL` (default 24h). `PendingApprovals()` reads the store.
- Tests: restart simulation = a second `Reconciler` on the same store resumes and runs the action once; approve+approve runs once;
  approve then deny never audits a denial; deny then approve never executes; expired -> Slack note, no execution.

**D3 Slack handler** (`slackapproval/slack.go`, `cmd/backend/main.go`): `InteractionHandler` takes a small `Decider` interface instead
of `store.Store`, answers within 3 s, and replaces the original message through the payload's `response_url` ("Approved by X, running" /
"Already denied by Y") so the buttons disappear. `response_url` is accepted only if it is https on `hooks.slack.com`.
- Tests: signature still checked first; duplicate click shows "already decided"; foreign `response_url` host is rejected.

**D4 stale approvals** (decision Q1): before executing a resumed approval, re-check that the target is still unhealthy (a one-shot
variant of the existing `verify` checks). Healthy now -> audit `approval_stale`, post a Slack note, run nothing.
Optional, cheap, recommended (decision Q5): persist `action_params` + `confidence` on `remediation_actions` for every action so
Incident detail can show exactly what ran.

Not in this scope (same bug class, listed so it is not forgotten): `awaiting` (incident context while the AI works) and
`restartAttempts` are also in memory and are lost on restart; a restart mid-diagnosis still ends in `diagnosis_orphaned`.

---

## Scope 2: cost hardening  (tasks C1-C3)

**C1 chat gets its own daily budget** (owner's ruling: separate budget). Files: `ai/ai/chat.py`, `consumer.py`/`__main__.py`,
`settings.py`, helm configmap, chat error mapping. A second `UsageMeter` instance for chat, limit `CHAT_DAILY_TOKEN_BUDGET`
(0 = off, like the diagnosis one). After every chat `meter.record(input+output)`; once spent, chat is refused with a typed error ->
backend `429 chat_budget_exhausted` -> chat page copy: "Today's AI budget for chat is used up. It resets at 00:00 UTC. Incident
diagnosis is not affected." Because the two budgets are separate, chat can never starve incident diagnosis.
Also (review doubt D3, recommended): the diagnosis budget is soft today - incidents with no matching rule are still investigated after it
is spent. Add a hard ceiling `DIAGNOSIS_HARD_TOKEN_CEILING` (default 2x the budget): past it the diagnosis is `none` and one Slack alert
is posted per day. Limits to state: in memory, per replica, counts are what the provider reported, not the bill.

**C2 prompt caching** (`ai/ai/promptcache.py`, `investigate.py`, `chat.py`, `usage.py`, `settings.py`):
correction to an earlier note: no custom agent wrapper is needed. `create_react_agent` exposes `prompt` and `pre_model_hook`.
(1) Pass the system prompt as a `SystemMessage` with a `cache_control` block (caches tools + system, the ~3-4K static prefix).
(2) A ~20-line `pre_model_hook` puts a rolling `cache_control` marker on the last message, so each tool round re-reads the earlier rounds
at the cached price. Behind `LLM_PROMPT_CACHE` (default off). `sum_usage` also returns `cache_read` and `cache_creation` tokens from
`usage_metadata["input_token_details"]`, and `diagnosis_usage` / `chat_usage` log them.
- Honest unknowns, settled by measuring and not by claiming: whether the OpenRouter path forwards `cache_control` (direct Anthropic
  does); the model's minimum cacheable length (a prefix below it silently does not cache). Gate for turning it on by default: a
  measured run (about 5 investigations and 5 chats with the real key) showing `cache_read > 0` and lower input tokens.
- Tests: hook output shape; flag off = messages untouched; usage parsing with and without cache details.

**C3 not planned:** diagnosis-result caching (no evidence of repeat incidents), model downgrade (no eval harness, so no quality claim).

---

## Scope 3: more actions the AI can take  (tasks A1-A5; order = value first, hygiene last)

**A1 detectors** (`k8swatch/watcher.go`, `knownReasons`, rbac): events only, no new informer.
- `BackoffLimitExceeded` on a Job -> failure mode `JobFailed`. The watcher currently drops every non-Pod object, so allow Kind `Job`
  and resolve the owning CronJob for the group key (`k8sresolve`, new `OwningCronJob`). `rbac-backend`: `jobs` get.
- Image pull signals gain a deterministic label `pull_cause` = `auth | not_found | unknown`, parsed from the kubelet message
  ("pull access denied", "unauthorized", "authentication required" vs "manifest unknown", "not found"). Tested on real message strings.
- `Evicted` on a Pod -> `PodEvicted`, handled by a RULE ONLY (never the LLM): a node-pressure storm evicts dozens of pods and must not
  become dozens of paid investigations. `ai/ai/analyzers.py` + a `RULE_ONLY_MODES` set in `diagnose.py`.

**A2 `suspend_cronjob`** (approval-only by default, decision Q3). Executor, MCP tool, `mcpexecute.Client`, catalog entry, verify rule,
params validation in Go and in `investigate.py`, prompt guidance, RBAC (`batch cronjobs get,patch` in `rbac-mcp-execute`).
- New read tool `describe_cronjob` (schedule, suspended, last 5 Jobs with status and failure reason) in `mcp-readonly-server`;
  `rbac-mcp-readonly` gets `batch cronjobs, jobs` get/list.
- Guard in Go, not trusted to the model: the executor re-reads the Jobs and refuses unless the last 3 Jobs of that CronJob all failed;
  already suspended is a no-op, not an error.
- Verify = read back `spec.suspend == true`. Outcome wording: "contained, not fixed". The Slack note says how to unsuspend. There is
  no unsuspend action; a human does that.

**A3 `set_image_pull_secret`** (approval-only), for `ImagePullError` with `pull_cause=auth`. Adds a Secret NAME to the Deployment's pod
template `imagePullSecrets` (never removes one). Owner's ruling: the human chooses the secret in Slack.
- The Slack approval message carries a dropdown (`static_select`) of candidate names plus Approve and Deny. Approve is refused until a
  name is chosen. Candidates come from objects SAGE can already read, with NO Secret access: `imagePullSecrets` on pods and on
  ServiceAccounts in the same namespace (new read tool `list_pull_secret_candidates(namespace)`; `rbac-mcp-readonly` gets
  `serviceaccounts` get/list). No candidate exists -> no buttons; the message says how to create a pull secret and that SAGE will not.
- The chosen name travels in the signed Slack payload and is stored with the decision (`pending_approvals.chosen_params`, part of D1).
  The executor recomputes the candidate set and refuses any name not in it, so neither the model nor a forged request can invent one.
- Verify = the existing rollout check. A wrong secret fails verification and is reported, not retried. Deployments only.
- Not in v1: typing a free-text name (a Slack modal); it could not be checked without reading Secrets.

**A4 `cleanup_failed_pod`** (auto, rule-only, lowest value: hygiene, and it removes evidence of node pressure). Only a pod in phase
`Failed` with a controller owner, deleted through the Eviction API with a UID precondition (no new RBAC verb; terminal pods are
expected to skip PDB checks - verify live). The pod's `status.reason` and `message` are written to the audit log BEFORE deletion.
Verify = the pod is gone. Build last; cut first if the scope runs long.

**A5 wiring for all of the above:** frontend `lib/permissions.ts` labels + `TrustLadder` copy + tests; `KNOWN_ACTIONS` and its drift
test; chat allowlist (`describe_cronjob` yes, `list_pull_secret_candidates` no); read-tool switches; `sage-dev` skill; `demo/`
commands (CronJob that exits 1; a Deployment on a private image with an existing pull secret in the namespace; an Evicted pod made by
patching a pod's status through `kubectl proxy`). Langfuse-hosted prompts need `python -m ai.seed_prompt` again.

---

## Order and gates
1. Phase 0 review loop (needs no deploy). 2. Scope 1. 3. Scope 2. 4. Scope 3 (A1 -> A2 -> A3 -> A4 -> A5).
After each scope: `go vet`, `go test -race ./...`, `uv run pytest`, `npm test && npm run lint && npx tsc --noEmit`, `helm lint` +
`helm template` (dummy values). Live checks on `kind-sage` need the redeploy the owner has not yet approved; until then nothing
here is verified against a real cluster, and every report says so.

## Decisions (owner's answers, 2026-12-11)
- Q1 stale approvals: skip with an audit + Slack note when the target is already healthy.  DECIDED
- Q2 chat budget: SEPARATE chat budget (`CHAT_DAILY_TOKEN_BUDGET`).  DECIDED
- Q3 `suspend_cronjob`: approval-only (always ask on Slack).  DECIDED
- Q4 pull secret: the human picks it in Slack from a dropdown of names found in the namespace; no Secret access.  DECIDED (my reading
  of the owner's free-text answer; confirm)
- Q5 persist action params and confidence for every action: yes (default, not yet asked).

## Phase 0 progress (PR #2 review loop)
Round 1 (Opus): 1 Critical, 3 Important, 3 Minor, 4 doubts. Report: `.superpowers/sdd/pr2-review/round1-findings.md`.
Triage and rulings are recorded in `.superpowers/sdd/pr2-review/ledger.md`.
