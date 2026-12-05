# Interactive Browser tab — design

Date: 2026-12-05. Status: awaiting approval.

## Intent

The person running a flow wants to see, in real time, what the agent does in a browser — as other AI agent tools show it — and to step in when the agent cannot proceed on its own: a CAPTCHA, or a form that needs data the agent does not have (credentials, personal details, a one-time code). After the human has helped, the agent continues from the same page with the same cookies.

Today none of this is possible. The `browser` tool (`backend/pkg/tools/browser.go`) is stateless: each call is one HTTP request to the `vxcontrol/scraper` container that loads a URL, returns markdown/HTML/links plus a PNG, and discards the page. The agent cannot click or type, and nothing survives between calls, so there is no page to watch and nothing a human could hand back.

## Goals

1. A browser session per flow that stays open between agent steps and keeps cookies, storage and the current page.
2. The agent can operate that browser: navigate, read the page, click, type, press keys, scroll, go back.
3. A **Browser** tab in the flow view that shows the session live to anyone allowed to view the flow.
4. The agent can request human help with a stated reason; the flow then waits until a human hands control back.
5. A human can take control at any moment, without being asked; the agent's browser actions pause until control is handed back.
6. The human's input events during a takeover — keystrokes, clicks, pasted text — never reach the logs, the database or the agent's context. What the page itself shows afterwards is not hidden: see "What stays private".

## Non-goals

- Replacing the existing `browser` tool. It stays, unchanged, for plain page reading and for the `web_search` internal engine.
- A real remote desktop: native file-picker dialogs, multiple windows, drag-and-drop of local files, audio, video-smooth frame rates.
- More than one tab per flow. A page that opens a new window is followed in the single visible tab.
- Automatic CAPTCHA solving, or detection of CAPTCHAs by the platform. The agent decides when it is stuck.
- Recording or replaying the live stream. The Screenshots tab remains the history.
- Surviving a backend restart. A restored flow starts with an empty browser session.
- Changing the `vxcontrol/scraper` image; its source is not in this repository.

## Anti-goals

- A second, unauthenticated way into a running flow. The live view and the input channel pass through the backend and its existing session and privilege checks; the browser's debugging port is never published to the host.
- The agent and the human driving the page at the same time.
- A flow that fails or silently moves on because nobody answered a help request. It waits, as `ask` does.
- A password typed by a human appearing in a tool-call log, a message log, a trace or an LLM prompt.

## Constraints

- New dependencies must carry an MIT-compatible license (CONTRIBUTING.md). `github.com/chromedp/chromedp` and `cdproto` are MIT; `gorilla/websocket` is already in `go.mod`; the frontend needs no new package.
- Agents are text models and are not assumed to see images. The agent's view of a page is text.
- `ASK_USER` (default `false`) already decides whether an agent may stop and ask a human. The help request obeys the same switch.
- The GraphQL schema is public and carries no descriptions (CLAUDE.md); comment and test rules in CLAUDE.md apply to everything added.
- A deployment without the new service must behave exactly as today.

## Approaches

**A. Headless Chromium driven over the Chrome DevTools Protocol, relayed by the backend — chosen.** A `browser` service in docker-compose runs Chromium. The Go backend connects to it over CDP and owns one isolated browser context per flow. CDP serves all three needs: the agent's actions, the live picture (`Page.startScreencast` JPEG frames) and human input (`Input.dispatch*Event`). The backend relays frames to the UI and input back over a WebSocket. One protocol, one driver, everything behind existing auth, no new frontend dependency. The cost: it is an image of the page rather than a desktop, so file pickers and popups need explicit handling, and the frame rate is watchable (5–15 fps) rather than smooth.

**B. Full remote desktop — Chromium in a virtual display, streamed by noVNC or neko.** True desktop fidelity and smooth video. Rejected for now: the human's channel would be separate from the agent's, so pause/resume must coordinate two independent drivers; the streamer is a new exposed endpoint whose auth has to be bridged to PentAGI sessions; the image is heavier and the frontend gains a viewer dependency.

**C. Add sessions to the existing scraper.** Ruled out: the image is built elsewhere.

**Not chosen: Chromium inside each flow's sandbox container.** Those images are user-selected and cannot be relied on to contain a browser.

The requester described outcomes and left the tooling open; A is the author's call.

## Design

### The browser service

A new compose service `browser` running a headless Chromium image that exposes the CDP port on `pentagi-network` only — no `ports:` mapping. Configuration: `BROWSER_URL` (CDP endpoint; empty disables the whole feature), `BROWSER_IMAGE`, `BROWSER_MAX_SESSIONS` (default 10). Mirrored in `.env.example`, `docker-compose.yml`, `pkg/config`, the installer wizard and `backend/docs/config.md`.

### Sessions — `backend/pkg/browser/`

A new package owning the CDP connection and a registry of sessions keyed by flow id. A session is created lazily on the first use by the agent and holds one browser context and one page with a fixed viewport (1280×800). It outlives tasks: a flow returns to `waiting` after every task and `Stop` only cancels the running one, and neither closes the session, so a login carries into the next task and the assistant. The session is closed by the flow's `Finish` and by its deletion. When a new session is needed at the cap, the least recently used session that is under agent control with no pending help request is closed to make room; if there is none, creation fails with an error the agent can read.

Each session has a **controller**: `agent` (default) or `human` (with the user id). Exactly one holds control. Agent actions run only while the controller is `agent`; human input events are accepted only from the user who holds control. The session also carries the pending help request, if any (reason text, time).

The flow's assistant shares the flow's session, as it shares the flow's containers.

### The agent tool

A new tool beside `browser`, named `web_session` (author's call), offered to every agent that has `browser` today, and only when `BROWSER_URL` is set. Actions:

| Action | Effect |
|---|---|
| `open` | navigate to a URL |
| `read` | return the current page as text |
| `click`, `type`, `press`, `select` | act on an element or send a key |
| `scroll`, `back` | move within the page or history |
| (`web_session_help`, a separate tool) | hand over to a human with a reason |

Every action returns the same shape: the current URL and title, then the page as text — a compact markdown rendering in which each interactive element (link, button, input, select) carries a short numeric reference the agent passes to `click`/`type`/`select`. References are valid for the snapshot they came from; an action on a stale reference returns an error telling the agent to `read` again. Output is capped in size like other tool results.

After each state-changing action a screenshot is stored through the existing `ScreenshotProvider`, so the Screenshots tab keeps its role as history.

The same private-address rules that `browser.go` applies when choosing a scraper do not apply here: there is one browser service and it reaches whatever `pentagi-network` reaches.

### Asking for help

Asking for help is a tool of its own, `web_session_help`, offered beside `web_session` only when `ASK_USER` is true; it is not an action of `web_session` because its absence without `ASK_USER` and its message logged as `ask` are per-tool properties in `registry.go`, and a per-action variant would need two schemas for one tool. It is **not** a barrier tool. `ask` exists only for the primary agent, whose chain is the one a user's input is written into; the agents that hold `web_session` are specialists and the assistant, and a barrier there would end the specialist's chain and lose the context that explains what it was doing on the page. Instead `web_session_help` blocks in place, inside the calling agent's chain:

1. It records the reason on the session, writes it to the flow's message log (the assistant's log when the assistant called it) and sets the flow — or the assistant — to `waiting`.
2. It waits, honouring the tool context, until the request is resolved. No tool deadline may apply to this wait; the builder confirms that none does on the path it takes.
3. It sets the status back to `running` and returns a fixed text stating that a human operated the browser, the human's optional note, and the current URL and page snapshot.

The request is resolved in one of two ways. The human takes control, acts, and presses **Hand back**, optionally with a short note ("logged in as the test user"). Or the human answers in the ordinary message box without touching the browser: while a help request is pending, the flow's (or assistant's) input is routed to the session as the note instead of starting new work.

The Browser tab shows the reason with a **Take control** button for as long as the request is pending.

### Taking control unasked

Any time the session exists, a user with edit rights on the flow may take control. From that moment an agent `web_session` action does not fail: it blocks until control returns, then runs against the page as the human left it and its result is prefixed with a line saying a human operated the browser in between. The wait honours the tool context, so stopping the flow releases it. The flow's status is not changed by an unasked takeover — the agent may be busy with other tools and is not waiting.

Control leaves the human when they press **Hand back**, when their connection has been gone for 60 seconds, or when another user with `flows.admin` takes it from them.

How control and a pending help request interact:

| Event | Control | Help request |
|---|---|---|
| **Hand back** while a request is pending | agent | resolved, with the note |
| **Hand back** with no request pending | agent | — ; the note is carried in the prefix of the agent's next `web_session` result |
| Controller disconnected for 60 seconds | agent | still pending; the flow keeps waiting |
| Admin takes control from another user | the admin | still pending |
| Message-box answer while someone is driving | unchanged | resolved; the agent resumes and its next `web_session` action blocks until hand-back |

### Live view and input — transport

A WebSocket endpoint `GET /api/v1/flows/:flowID/browser/ws`, behind the same auth tier as the other flow routes. Viewing requires `flows.view` on that flow; sending input requires holding control, which requires `flows.edit`.

- Server → client, binary: JPEG frames from the screencast. The screencast runs only while at least one viewer is connected; frames are dropped, not queued, for a slow client.
- Server → client, JSON: session state — exists or not, URL, title, controller, pending help request.
- Client → server, JSON: `take`, `release` (with optional note), and while in control `mouse`, `wheel`, `key`, `text`, `navigate`, `back`, `reload`. Coordinates are in viewport pixels.

Input messages are forwarded to CDP and are not logged at any level, not traced and not stored.

So that the tab can show an attention mark without an open socket, the GraphQL `Flow` type gains a small `browser` field (`active`, `controller`, `helpReason`) kept current through the existing `flowUpdated` subscription. No triple-quoted descriptions; regenerate gqlgen, swag and the frontend types.

### What stays private

Input messages are the only thing withheld. Everything the page displays is treated like any other page content: it is in the live frames every viewer of the flow sees, in the screenshot stored after the agent's next action, in the URL, and in the text snapshot the agent reads. A human who types a value into a visible field should expect the agent to be able to read it back — that is usually the point of filling a form for it.

One exception protects the common secret: the text snapshot never includes the value of a password-type input, and the agent's `type` action is the only way a value enters one from the agent's side.

### The Browser tab — `frontend/src/features/flows/browser/`

Added to `flow-tabs.tsx` after Screenshots, shown only when the backend reports the feature enabled (a `Settings` flag beside `askUser`).

```
[Terminal][Tasks][Agents]…[Screenshots][Browser ●]
┌───────────────────────────────────────────────┐
│ ← → ⟳  https://target.example/login           │
├───────────────────────────────────────────────┤
│                                               │
│            (live page, read-only)             │
│                                               │
├───────────────────────────────────────────────┤
│ ⚠ Agent needs help: "CAPTCHA on login form"   │
│                 [Take control]                │
└───────────────────────────────────────────────┘
 while in control:  ● You are driving   [note…] [Hand back to agent]
```

- Frames are drawn on a canvas scaled to fit; pointer coordinates are mapped back to the viewport.
- Watching: the page is inert, the address bar is read-only, a quiet **Take control** button is always present.
- In control: the canvas takes focus and forwards pointer, wheel and keyboard events; the address bar and back/reload work; a visible banner says the agent is paused.
- Someone else in control: a banner names them; input stays disabled.
- No session yet: an empty state ("The agent has not opened a browser in this flow").
- The tab trigger shows a dot while a help request is pending.

Socket handling lives in a hook under the feature; the tab follows the placement rules in CLAUDE.md.

### Prompts

The agent prompts that describe `browser` gain a short section: prefer `browser` for reading a URL, use `web_session` when a page must be operated or a login must persist, and call `web_session_help` — rather than guessing or inventing data — when a CAPTCHA appears or a form needs information the agent was not given.

### Failure behaviour

- Browser service unreachable or CDP connection lost: the action returns a readable error to the agent; the session is discarded and the next action creates a fresh one. The tab shows the empty state.
- Page crash or navigation timeout: readable error, session kept.
- Viewer socket dropped: the tab reconnects; state is resent on connect.

### Testing

- `pkg/browser`: sessions, control hand-over and blocking against a fake CDP target behind an interface, with context-aware doubles; the suite that needs a real Chromium skips itself when none is reachable, as `pkg/docker` does.
- Tool: through `Handle`, including stale references, the blocked-while-human path, each row of the control table, `web_session_help` being absent when `ASK_USER` is false, and a password input's value being absent from the snapshot.
- Server: the WebSocket handler via `httptest` — privilege checks, input refused without control, and a test that typed text appears in no log record.
- Frontend: Vitest for the hook and coordinate mapping; a mock-tier Playwright spec with a cassette that replays a few frames and state changes.

## Left to the builder

- The Chromium image (for example `chromedp/headless-shell`) and its pinning, subject to the license rule.
- How the page-to-text snapshot and element references are produced (accessibility tree or DOM walk), and the size cap.
- Screencast quality and frame-rate settings; the reconnect policy in the hook.
- Whether control state is a mutex with a condition or a channel; package-internal structure.
- Whether a new `MsglogType`/tool-call classification is needed or existing values suffice; if a migration is needed it follows the enum-rebuild pattern.
- Exact wording of prompts, banners and errors.
