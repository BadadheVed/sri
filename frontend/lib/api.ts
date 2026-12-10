// Typed client for the SAGE backend API, for the browser. Requests go to the
// same origin under /api, where the proxy route handler forwards them to the
// Go backend, so there is no CORS and the HttpOnly session cookie travels
// with every call. Server components use lib/api-server.ts instead.

import type {
  ApiErrorBody,
  Cluster,
  ChatMessage,
  ChatReply,
  CreatedCluster,
  CredentialsSettings,
  CredentialsUpdate,
  IncidentDetail,
  IncidentFilter,
  IncidentSummary,
  LoginInput,
  NewCluster,
  Overview,
  OverviewWindow,
  PermissionsSettings,
  PermissionsUpdate,
  Providers,
  RemediationSettings,
  RemediationUpdate,
  RotatedToken,
  SignUpInput,
  TopologyTicket,
  User,
} from "@/lib/types";

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

function isErrorBody(value: unknown): value is ApiErrorBody {
  if (typeof value !== "object" || value === null) return false;
  const error = (value as { error?: unknown }).error;
  if (typeof error !== "object" || error === null) return false;
  const { code, message } = error as { code?: unknown; message?: unknown };
  return typeof code === "string" && typeof message === "string";
}

// Builds the error for a non-2xx response. A proxy, load balancer or crashed
// backend can answer with HTML or nothing, so a body that is not the
// documented error shape still produces a usable ApiError.
export async function errorFromResponse(res: Response): Promise<ApiError> {
  const fallback = res.statusText || `Request failed with status ${res.status}`;
  try {
    const body: unknown = await res.json();
    if (isErrorBody(body)) return new ApiError(res.status, body.error.code, body.error.message);
  } catch {
    // Not JSON: use the fallback below.
  }
  return new ApiError(res.status, "unknown", fallback);
}

// Parses a successful response: 204 has no body.
export async function parseResponse<T>(res: Response): Promise<T> {
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

async function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  const init: RequestInit = { method, credentials: "same-origin", headers, signal };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const res = await fetch(`/api${path}`, init);
  if (!res.ok) throw await errorFromResponse(res);
  return parseResponse<T>(res);
}

type Query = Record<string, string | number | undefined>;

// Returns "" or "?a=b", skipping undefined values.
function queryString(params: Query = {}): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined) search.set(key, String(value));
  }
  const text = search.toString();
  return text ? `?${text}` : "";
}

// Ids are path segments. The proxy rejects anything outside [A-Za-z0-9._~-],
// which UUIDs satisfy, so encoding here only matters for a malformed id.
function segment(id: string): string {
  return encodeURIComponent(id);
}

// A null list (an unset Go slice) counts as an empty one.
function orEmpty<T>(list: T[] | null): T[] {
  return list ?? [];
}

export const auth = {
  providers: () => request<Providers>("GET", "/auth/providers"),
  signup: (input: SignUpInput) => request<{ user: User }>("POST", "/auth/signup", input),
  login: (input: LoginInput) => request<{ user: User }>("POST", "/auth/login", input),
  logout: () => request<void>("POST", "/auth/logout"),
  me: () => request<User>("GET", "/auth/me"),
};

export const clusters = {
  // Clusters come back as a bare array, incidents wrapped in {items}.
  list: async () => orEmpty(await request<Cluster[] | null>("GET", "/clusters")),
  get: (id: string) => request<Cluster>("GET", `/clusters/${segment(id)}`),
  create: (input: NewCluster) => request<CreatedCluster>("POST", "/clusters", input),
  rotateToken: (id: string) =>
    request<RotatedToken>("POST", `/clusters/${segment(id)}/rotate-token`),
  remove: (id: string) => request<void>("DELETE", `/clusters/${segment(id)}`),
};

export const incidents = {
  list: async (params: IncidentFilter = {}) => {
    const res = await request<{ items: IncidentSummary[] | null }>(
      "GET",
      `/incidents${queryString({ ...params })}`,
    );
    return orEmpty(res.items);
  },
  get: (id: string) => request<IncidentDetail>("GET", `/incidents/${segment(id)}`),
};

// The parameter is not called "window" so it cannot shadow the browser global.
export const overview = (range?: OverviewWindow) =>
  request<Overview>("GET", `/overview${queryString({ window: range })}`);

export const settings = {
  getRemediation: () => request<RemediationSettings>("GET", "/settings/remediation"),
  // Only the writable fields are sent: the backend rejects unknown ones, so a
  // GET result passed straight back must not carry its read-only source.
  putRemediation: (input: RemediationUpdate) =>
    request<RemediationSettings>("PUT", "/settings/remediation", {
      mode: input.mode,
      max_auto_remediations: input.max_auto_remediations,
    }),
  getPermissions: () => request<PermissionsSettings>("GET", "/settings/permissions"),
  putPermissions: (input: PermissionsUpdate) =>
    request<PermissionsSettings>("PUT", "/settings/permissions", input),
  getCredentials: () => request<CredentialsSettings>("GET", "/settings/credentials"),
  putCredentials: (input: CredentialsUpdate) =>
    request<CredentialsSettings>("PUT", "/settings/credentials", input),
};

export const topologyTicket = (signal?: AbortSignal) =>
  request<TopologyTicket>("POST", "/topology/ticket", undefined, signal);

export const chat = (messages: ChatMessage[], signal?: AbortSignal) =>
  request<ChatReply>("POST", "/chat", { messages }, signal);
