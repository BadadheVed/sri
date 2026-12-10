# SAGE frontend

SAGE (Self-healing Autonomous Guardian Engine) watches a Kubernetes cluster, diagnoses
failures with a read-only AI, and applies a fix only when the settings allow it. This
is its web app: incidents, clusters, live topology and settings. It is a Next.js 16 app
(React 19, Tailwind 4) that talks to the SAGE Go backend through its own server.

## Pages and who can open them

The proxy and the signed-in layout check the session. "Signed in" means any role. Admins
can change things; viewers see the same pages read-only.

| Route | Access | What it shows |
| --- | --- | --- |
| `/` | Anyone | Shows nothing itself. Redirects to `/overview` when a session cookie is present, otherwise to `/sign-in`. |
| `/sign-in` | Anyone (signed-in users are sent to `/overview`) | Sign in. |
| `/sign-up` | Anyone (signed-in users are sent to `/overview`) | Create an account. Sign-up is open only when the backend allows it. New accounts are viewers. The first account is created with the setup token and becomes admin. |
| `/overview` | Signed in | Incident summary for the selected cluster. |
| `/incidents` | Signed in | Incident list with filters. |
| `/incidents/[id]` | Signed in | One incident: its facts and timeline. |
| `/topology` | Signed in | Live service graph. Needs `NEXT_PUBLIC_TOPOLOGY_WS_URL` and a backend with topology enabled. |
| `/clusters` | Signed in | Registered clusters. Connecting a cluster is admin-only. |
| `/clusters/new` | Signed in; viewers see a notice | Connect-a-cluster wizard. Admin only. |
| `/clusters/[id]` | Signed in | Cluster detail. Rotating the token and deleting the cluster are admin-only. |
| `/settings` | Signed in | Redirects to `/settings/remediation`. |
| `/settings/remediation` | Signed in; editing is admin-only | Mode (`auto` or `manual`) and limits. |
| `/settings/permissions` | Signed in; editing is admin-only | Read-only tools, fixes SAGE may run, and the locked safety floor. |
| `/settings/credentials` | Admins see API keys and integrations; viewers see a notice | API keys and integrations. |
| Any other address | Anyone | Themed "Page not found". |

The active cluster is kept in the `cluster` query parameter, so it survives navigation.

## Environment variables

Copy `.env.local.example` to `.env.local` and edit it. `BACKEND_URL` has a default in the code; `NEXT_PUBLIC_TOPOLOGY_WS_URL` has none.

| Variable | Read by | Purpose |
| --- | --- | --- |
| `BACKEND_URL` | The Next.js server only | Where `/api/*` requests are forwarded. Default `http://localhost:8080`. It must be an `http` or `https` URL. It is never sent to the browser, so it has no `NEXT_PUBLIC_` prefix. |
| `NEXT_PUBLIC_TOPOLOGY_WS_URL` | The browser | The backend's topology WebSocket, for example `ws://localhost:8080/ws/topology`. Not a secret. If it is unset, `/topology` says live topology is not configured. |

`NEXT_PUBLIC_*` values are inlined at `next build`, so changing `NEXT_PUBLIC_TOPOLOGY_WS_URL` needs a rebuild. `BACKEND_URL` is read at runtime and does not.
An `https` page cannot open a `ws://` URL, so behind TLS use `wss://`.

## Running locally

1. Start the backend on port 8080 (`BACKEND_HTTP_ADDR` defaults to `:8080`). For local
   plain HTTP, set these on the backend:
   - `ALLOWED_ORIGINS=http://localhost:3000`, so the origin check accepts the frontend.
     Browser requests going through the proxy and the topology WebSocket both need it.
   - `COOKIE_SECURE=false`, because cookies marked `Secure` are not sent over plain HTTP.
2. Start the frontend:

   ```bash
   cd frontend
   cp .env.local.example .env.local
   npm install
   npm run dev
   ```

3. Open <http://localhost:3000>. With no accounts yet, the sign-up page asks for the
   setup token. The backend generates it at boot and logs it once, labelled
   `first-run setup token`, while no admin exists. If you set `SETUP_TOKEN` on the
   backend, use that value instead. Whoever creates the first account becomes the admin.

## Scripts

| Command | What it does |
| --- | --- |
| `npm run dev` | Development server on port 3000. |
| `npm run build` | Production build. |
| `npm start` | Serves the production build. Run `npm run build` first. |
| `npm test` | Jest unit and component tests. |
| `npm run lint` | ESLint (`eslint.config.mjs`). |

## How the API proxy works

The browser never calls the backend directly. Every API call goes to the frontend's own
origin, and the frontend forwards it.

- `app/api/[...path]/route.ts` forwards `GET`, `POST`, `PUT`, `PATCH` and `DELETE` to
  `BACKEND_URL` under `/api/`. Only that prefix can be reached. Other backend paths, such
  as `/ws` and `/slack`, cannot be addressed through it.
- Path segments may contain only letters, digits and `. _ ~ -`. Encoded characters, `.` and
  `..` are refused, so a request cannot change which backend path it reaches.
- Only a short list of request headers is forwarded (cookie, content-type, accept, origin,
  user-agent, accept-language and x-forwarded-for). `Origin` is passed unchanged, because
  the backend's origin check compares it to `ALLOWED_ORIGINS`.
- Request bodies are capped at 1 MiB, and the upstream call times out after 15 seconds.
  Redirects are not followed; they go back to the browser.
- `proxy.ts` runs before pages load. It sends `/` to `/overview` when a session cookie
  is present and to `/sign-in` when it is not, and sends visitors without a session cookie
  to `/sign-in` from every page behind sign-in. It checks only that the cookie exists. The
  signed-in layout then asks the backend (`GET /api/auth/me`) whether the session is valid,
  so an expired cookie goes `/` → `/overview` → `/sign-in`.

Why it is built this way:

- **Same origin, no CORS.** The browser talks to one origin, so there is no cross-origin
  setup, and the backend's HttpOnly session cookie passes straight through the proxy.
- **The backend address stays server-side.** It is read at runtime, so changing it needs
  no rebuild and no public variable.
- **Little is forwarded.** The proxy is reachable by anyone who can reach the frontend, so
  it allows only the methods, paths and headers listed above.

Live topology is the one exception. The browser first asks the proxy for a single-use
ticket (`POST /api/topology/ticket`), then opens the WebSocket to `NEXT_PUBLIC_TOPOLOGY_WS_URL`
directly with `?ticket=`. A new ticket is requested for every connection attempt, including
reconnects. If the server has topology switched off, the page says so and offers "Try again".

The proxy does not forward `Authorization`, so cluster agents send their heartbeat directly to the backend, not through this web app. The Helm chart does not deploy the web app or expose that route yet.

## Theming

- Two full themes, dark and light, defined as colour tokens on `:root` in
  `app/globals.css`. Components use token classes only, never raw colours.
- The toggle in the header has three choices: System, Light and Dark. System is the
  default. It follows the OS, and with no light preference it shows dark.
- The choice is saved in `localStorage` under `sage-theme`. A small script in
  `app/layout.tsx` sets the theme before first paint. Other open tabs follow the change.
- Forced-colours mode (Windows high contrast) keeps checkbox and switch state visible.

## Limits

These are the current limits of the software. They are not hidden in the UI.

- **Remote clusters only register and wait.** The agent that would run inside a remote
  cluster is not built yet, so a remote cluster can be registered but SAGE gets no data
  from it. The connect wizard waits for its first heartbeat.
- **Slack approval is recorded, not acted on.** An approval or rejection is stored on the
  incident, but it does not resume the held fix.
- **Read-tool toggles are advisory.** The "Look" permissions are enforced only by the AI
  service. The read-only tool server does not enforce them.
- **The safety floor is locked.** Deleting volumes, scaling a workload to zero and deleting
  a node always need a person, in every mode. The settings screen shows them as locked and
  no setting changes that.
- **Manual mode holds every enabled fix** for approval; fixes switched off in Settings are
  skipped. In auto mode only the fixes enabled in Settings run.
