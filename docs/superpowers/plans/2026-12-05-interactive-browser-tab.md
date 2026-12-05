# Interactive Browser Tab Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give each flow a persistent browser the agent operates, show it live in a Browser tab, and let a human take control for CAPTCHAs and forms, with the agent paused meanwhile.

**Architecture:** A new `browser` compose service runs headless Chromium. A new Go package `pkg/browser` owns one session per flow (control state, help requests, a `Page` behind an interface, a chromedp implementation). Agents reach it through two new tools; the UI reaches it through one WebSocket endpoint relayed by the backend; a small GraphQL field carries the state the tab badge needs.

**Tech Stack:** Go, `github.com/chromedp/chromedp` (MIT), `gorilla/websocket` (already in `go.mod`), gqlgen, React + TypeScript, Vitest, Playwright.

**Spec:** `docs/superpowers/specs/2026-12-05-interactive-browser-tab-design.md`

## Global Constraints

- Feature is off when `BROWSER_URL` is empty: no new tool is offered, the WebSocket route answers 404, `Settings.browserEnabled` is false, the tab is hidden. Behaviour is otherwise exactly as today.
- Viewport is fixed at 1280×800. Disconnect grace is 60 seconds. `BROWSER_MAX_SESSIONS` defaults to 10.
- Human input events are never logged, traced or stored, at any level.
- The CDP port is never published: the compose service has no `ports:` mapping.
- New dependencies must be MIT, Apache-2.0, BSD, ISC, MPL-2.0 or 0BSD; after adding one run `./scripts/generate-licenses.sh` and commit the result.
- **No database change.** No migration and no `sqlc generate` in this plan: tool calls and message logs use existing columns and the existing `MsglogType` values (`browser`, `ask`). If a task finds it needs a migration, stop and raise it.
- **Test placement (CLAUDE.md):** tests of `x.go` live in `x_test.go`; shared doubles in the package's `fixtures_test.go`; no file named after this feature except the source files it adds. Names are `Test<Component>_<Unit>_<Behaviour>`; subtests are lower-case sentences.
- **Test strength (CLAUDE.md):** doubles return `ctx.Err()` once their context is done; expected values are literals; test through the public entry (`Handle`, the Gin handler via `httptest`, `resolver.Query().X`); every blocking wait sits in a `select` with a timeout that fails with a reason; timing assertions are lower bounds; errors are checked with `errors.Is` or distinguishing text.
- **Proof:** each new backend test is shown failing by the mutation named in its task, made in a throwaway copy of the tree (`cp -r backend "$SCRATCH/mut" && cd "$SCRATCH/mut"`), never in the working copy. Run packages with `go test -race -count=1` and without `-trimpath`.
- **Codegen:** after a `schema.graphqls` edit run, in order, `go run github.com/99designs/gqlgen --config ./gqlgen/gqlgen.yml` (`backend/`), the `swag init …` line from CLAUDE.md (`backend/`), `pnpm run graphql:generate` (`frontend/`), and commit all outputs in the same commit. The schema carries no triple-quoted descriptions and no field comments.
- Comments follow CLAUDE.md "Code Comments": only what the code cannot show; none in tests beyond one line where the name does not say it. Markdown paragraphs are one line each.
- Before first backend test run on a fresh clone: `go generate ./cmd/installer/files/` in `backend/`.

## Review Focus

1. **Flow stopped while a help request is pending** — the blocked tool returns, the request is cleared, and the flow is not left in `waiting` by the tool's cleanup. Pinned in Task 6.
2. **Browser service dies while a human holds control** — a blocked agent action returns a readable error instead of hanging, and the session is discarded with its control state. Pinned in Task 3.
3. **A viewer who is not the controller sends input or `release`** — refused, and the controller's hold is unaffected. Pinned in Task 8.
4. **Non-web URLs** (`file:///etc/passwd`, `chrome://settings`, `javascript:`) passed to `open` by the agent or `navigate` by a human — refused before reaching Chromium. Pinned in Tasks 5 and 8.
5. **Feature disabled** — every surface listed in the first global constraint. Pinned in Tasks 5, 7 and 8.

## File Structure

| File | Responsibility |
|---|---|
| `backend/pkg/browser/session.go` | One flow's session: who holds control, the pending help request, serialising agent actions, fan-out of frames and state |
| `backend/pkg/browser/manager.go` | Registry of sessions by flow id: lazy creation, cap and eviction, close, change notification |
| `backend/pkg/browser/snapshot.go` | Pure rendering of a page's elements to the text the agent reads |
| `backend/pkg/browser/cdp.go` | `Driver`/`Page` implemented over chromedp |
| `backend/pkg/browser/fixtures_test.go` | Fake `Driver` and `Page` shared by the package's tests |
| `backend/pkg/tools/web_session.go` | The `web_session` and `web_session_help` tool handlers |
| `backend/pkg/server/services/browser.go` | The WebSocket handler |
| `frontend/src/features/flows/browser/` | `flow-browser.tsx` (tab), `use-browser-socket.ts` (socket hook), `browser-coordinates.ts` (pointer mapping) |

Modified: `pkg/config/config.go`, `docker-compose.yml`, `.env.example`, `pkg/tools/{registry,args,tools}.go`, `pkg/controller/{flow,flows,assistant}.go`, `pkg/graph/schema.graphqls` and its generated outputs, `gqlgen/gqlgen.yml`, `pkg/graph/{resolver,schema.resolvers}.go`, `pkg/server/router.go`, `cmd/pentagi/main.go`, `pkg/templates/`, `frontend/graphql-schema.graphql`, `frontend/src/features/flows/flow-tabs.tsx`, `frontend/src/hooks/use-flow-tab-detection.ts`, installer wizard, docs.

**One refinement of the spec, made here and written back into it in Task 5:** asking for help is its own tool, `web_session_help`, rather than a `request_help` action of `web_session`. It must be absent when `ASK_USER` is false and its message must be logged as `ask`; both are per-tool properties in `registry.go` (`getMessageType`, conditional registration), and a per-action variant would need two schemas for one tool.

---

### Task 1: Configuration and the compose service

**Files:**
- Modify: `backend/pkg/config/config.go`, `backend/pkg/config/config_test.go`, `.env.example`, `docker-compose.yml`, `backend/docs/config.md`

**Interfaces:**
- Produces: `Config.BrowserURL string` (`env:"BROWSER_URL"`), `Config.BrowserMaxSessions int` (`env:"BROWSER_MAX_SESSIONS" envDefault:"10"`).

- [ ] **Step 1: Write the failing test** in `config_test.go`, beside the existing `envDefault` assertions. Add `BROWSER_URL` and `BROWSER_MAX_SESSIONS` to the `clearConfigEnv` list.

```go
func TestConfig_NewConfig_BrowserDefaults(t *testing.T) {
	clearConfigEnv(t)
	cfg, err := NewConfig()
	require.NoError(t, err)
	assert.Equal(t, "", cfg.BrowserURL)
	assert.Equal(t, 10, cfg.BrowserMaxSessions)
}
```

- [ ] **Step 2: Run** `go test ./pkg/config/ -run TestConfig_NewConfig_BrowserDefaults -count=1` — expected: compile failure, `cfg.BrowserURL undefined`.
- [ ] **Step 3: Add the two fields** to `Config` under a `// === Browser Session Service ===` group after the scraper fields. Match how the neighbouring tests obtain a config if `NewConfig` is not the entry they use.
- [ ] **Step 4: Run the test** — expected: PASS.
- [ ] **Step 5: Add the compose service** `browser` to `docker-compose.yml` after `scraper`: `image: ${BROWSER_IMAGE:-chromedp/headless-shell:latest}`, `restart: unless-stopped`, `container_name: browser`, `hostname: browser`, `expose: [9222/tcp]`, **no `ports:`**, `networks: [pentagi-network]`, `shm_size: 2g`, the same `logging` block as `scraper`. Pass `BROWSER_URL=${BROWSER_URL:-}` and `BROWSER_MAX_SESSIONS=${BROWSER_MAX_SESSIONS:-10}` to the `pentagi` service. Verify the image's license before pinning; any Chromium headless image with a compatible license is acceptable.
- [ ] **Step 6: Mirror in `.env.example`** after the scraper block: `BROWSER_IMAGE=chromedp/headless-shell:latest`, `BROWSER_URL=ws://browser:9222`, `BROWSER_MAX_SESSIONS=10`, with a one-line `##` comment that an empty `BROWSER_URL` disables interactive browsing. Add the three variables to `backend/docs/config.md` in the style of the scraper section.
- [ ] **Step 7: Verify** `docker compose config >/dev/null` exits 0 (skip with a note if Docker is unavailable).
- [ ] **Step 8: Commit** — `feat(config): browser session service settings and compose service`.

---

### Task 2: Session control state

**Files:**
- Create: `backend/pkg/browser/session.go`, `backend/pkg/browser/session_test.go`, `backend/pkg/browser/fixtures_test.go`

**Interfaces:**
- Produces:

```go
package browser

var (
	ErrControlHeld   = errors.New("browser is controlled by another user")
	ErrNotController = errors.New("caller does not hold browser control")
	ErrHelpPending   = errors.New("a help request is already pending")
	ErrSessionClosed = errors.New("browser session closed")
)

type State struct {
	Active       bool
	URL, Title   string
	HumanControl bool
	ControllerID int64  // 0 unless HumanControl
	HelpReason   string // "" when none pending
}

type MouseEvent struct{ Action, Button string; X, Y float64 }           // Action: move|down|up
type WheelEvent struct{ X, Y, DeltaX, DeltaY float64 }
type KeyEvent   struct{ Action, Key, Code string; Modifiers int }       // Action: down|up

type Page interface {
	Navigate(ctx context.Context, url string) error
	Back(ctx context.Context) error
	Reload(ctx context.Context) error
	Location(ctx context.Context) (url, title string, err error)
	Elements(ctx context.Context) ([]Element, string, error) // interactive elements, page text
	Click(ctx context.Context, nodeID int64) error
	Type(ctx context.Context, nodeID int64, text string) error
	Select(ctx context.Context, nodeID int64, value string) error
	Press(ctx context.Context, key string) error
	Scroll(ctx context.Context, deltaY float64) error
	Screenshot(ctx context.Context) ([]byte, error) // PNG
	StartScreencast(ctx context.Context, onFrame func(jpeg []byte)) (stop func(), err error)
	DispatchMouse(ctx context.Context, ev MouseEvent) error
	DispatchWheel(ctx context.Context, ev WheelEvent) error
	DispatchKey(ctx context.Context, ev KeyEvent) error
	InsertText(ctx context.Context, text string) error
	Close() error
}

// Result of an agent action: whether a human drove the page since the agent's previous action, and their note.
type Intervention struct{ Occurred bool; Note string }

func newSession(page Page, grace time.Duration, onChange func()) *Session
func (s *Session) Do(ctx context.Context, fn func(Page) error) (Intervention, error) // blocks while a human holds control
func (s *Session) Take(userID int64, admin bool) error
func (s *Session) Release(userID int64, note string) error
func (s *Session) Disconnected(userID int64) // starts the grace timer
func (s *Session) Reconnected(userID int64)  // cancels it
func (s *Session) Human(ctx context.Context, userID int64, fn func(Page) error) error // ErrNotController otherwise
func (s *Session) RequestHelp(ctx context.Context, reason string) (note string, err error)
func (s *Session) ResolveHelp(note string) bool // false when none pending
func (s *Session) State() State
func (s *Session) Subscribe() (frames <-chan []byte, states <-chan State, cancel func())
func (s *Session) close()
```

`Element` is defined in Task 4; until then declare `type Element struct{}` here and let Task 4 fill it.

- [ ] **Step 1: Write `fixtures_test.go`** with `fakePage`: records calls in order under a mutex, every method returns `ctx.Err()` when its context is done, `failWith error` makes every call return it, `StartScreencast` stores `onFrame` so a test can push frames.
- [ ] **Step 2: Write the failing tests** in `session_test.go`. Each asserts exactly what its name says; use `grace = 50*time.Millisecond`.

| Test | Asserts |
|---|---|
| `TestSession_Do_RunsWhenAgentHoldsControl` | `fn` called once; `Intervention{}` returned |
| `TestSession_Do_BlocksUntilHumanReleases` | after `Take(7,false)`, `Do` has not called `fn` after 100 ms; after `Release(7,"logged in")` it returns `Intervention{Occurred:true, Note:"logged in"}` |
| `TestSession_Do_ReportsInterventionOnlyOnce` | the `Do` after the one above returns `Intervention{}` |
| `TestSession_Do_ReturnsContextErrorWhileBlocked` | cancelled ctx → `errors.Is(err, context.Canceled)`, `fn` never called |
| `TestSession_Take_RefusesSecondUser` | `Take(8,false)` → `ErrControlHeld`; `State().ControllerID == 7` |
| `TestSession_Take_AdminDisplacesController` | `Take(8,true)` → nil; `ControllerID == 8` |
| `TestSession_Release_RefusesNonController` | `Release(8,"")` → `ErrNotController`; `HumanControl` still true |
| `TestSession_Human_RefusesNonController` | `ErrNotController`; `fakePage` recorded no call |
| `TestSession_Disconnected_ReturnsControlAfterGrace` | not before 50 ms (lower bound); `HumanControl == false` within 2 s |
| `TestSession_Reconnected_KeepsControl` | still `HumanControl` 150 ms after `Disconnected`+`Reconnected` |
| `TestSession_RequestHelp_ReturnsNoteOnRelease` | `State().HelpReason == "CAPTCHA on login"` while blocked; `Release(7,"solved")` → note `"solved"`, `HelpReason == ""` |
| `TestSession_RequestHelp_ReturnsNoteOnResolveHelp` | `ResolveHelp("use admin/admin")` → that note; control unchanged |
| `TestSession_RequestHelp_StaysPendingAfterGraceExpiry` | disconnect grace passes, `HelpReason` still set, call still blocked |
| `TestSession_RequestHelp_StaysPendingAfterAdminTakeover` | same after `Take(8,true)` |
| `TestSession_RequestHelp_ClearsRequestOnContextCancel` | `errors.Is(err, context.Canceled)`; `HelpReason == ""` |
| `TestSession_RequestHelp_RefusesSecondRequest` | `ErrHelpPending` |
| `TestSession_ResolveHelp_KeepsHumanControl` | resolved while 7 drives: `HumanControl` true; a following `Do` blocks until `Release` |
| `TestSession_Subscribe_DropsFramesForSlowReader` | pushing 100 frames with no reader returns within 2 s and a later read yields a frame |
| `TestSession_State_NotifiesOnChange` | `onChange` count is 1 after `Take`, 2 after `Release` |

- [ ] **Step 3: Run** `go test ./pkg/browser/ -race -count=1` — expected: compile failure.
- [ ] **Step 4: Implement `session.go`.** One mutex guards control and help state; agent actions wait on a condition (or channel) that also wakes on context cancellation and on `close()`, which makes waiters return `ErrSessionClosed`. A `Release` with no pending request stores its note for the next `Do`. The screencast is started on the first subscriber and stopped with the last. `Human` never logs its arguments.
- [ ] **Step 5: Run the package** — expected: PASS under `-race`.
- [ ] **Step 6: Mutation proof** (throwaway copy): make `Do` skip the wait for human control → `TestSession_Do_BlocksUntilHumanReleases` fails; make grace expiry clear the help request → `…StaysPendingAfterGraceExpiry` fails.
- [ ] **Step 7: Commit** — `feat(browser): per-flow session control and help requests`.

---

### Task 3: Session manager

**Files:**
- Create: `backend/pkg/browser/manager.go`, `backend/pkg/browser/manager_test.go`
- Modify: `backend/pkg/browser/fixtures_test.go` (add `fakeDriver`)

**Interfaces:**
- Consumes: Task 2.
- Produces:

```go
var ErrSessionLimit = errors.New("browser session limit reached")

type Driver interface {
	NewPage(ctx context.Context) (Page, error) // isolated context, 1280×800
	Close() error
}

type Option func(*Manager)
func WithDisconnectGrace(d time.Duration) Option // default 60s; tests pass 50ms

func NewManager(driver Driver, maxSessions int, opts ...Option) *Manager // driver nil => disabled
func (m *Manager) Enabled() bool                         // safe on a nil *Manager
func (m *Manager) SetOnChange(fn func(flowID int64))
func (m *Manager) Acquire(ctx context.Context, flowID int64) (*Session, error)
func (m *Manager) Get(flowID int64) (*Session, bool)
func (m *Manager) State(flowID int64) State // zero State when absent or disabled
func (m *Manager) ResolveHelp(flowID int64, note string) bool
func (m *Manager) Discard(flowID int64) // close and forget; used on driver failure and flow end
```

- [ ] **Step 1: Write the failing tests** in `manager_test.go`.

| Test | Asserts |
|---|---|
| `TestManager_Enabled_FalseOnNilAndWithoutDriver` | both `false` |
| `TestManager_Acquire_ReusesSessionOfFlow` | same pointer twice; `fakeDriver` created 1 page |
| `TestManager_Acquire_EvictsLeastRecentlyUsedIdleSession` | cap 2, flows 1,2 acquired, flow 1 used again, acquire 3 → flow 2 gone, 1 and 3 present |
| `TestManager_Acquire_NeverEvictsHumanControlledOrHelpPending` | cap 2, flow 1 human-controlled, flow 2 help pending, acquire 3 → `errors.Is(err, ErrSessionLimit)`, both still present |
| `TestManager_Acquire_FailsWhenDisabled` | error text contains `"not configured"` |
| `TestManager_Discard_UnblocksWaitingAgent` | human holds control, agent `Do` blocked, `Discard` → `Do` returns `ErrSessionClosed` within 2 s; `State(flow)` is the zero value |
| `TestManager_State_ZeroForUnknownFlow` | `State(99) == State{}` |
| `TestManager_SetOnChange_ReceivesFlowID` | `Take` on flow 5's session calls `fn(5)` |

- [ ] **Step 2: Run** — expected: compile failure.
- [ ] **Step 3: Implement `manager.go`.** Track last use per session for eviction; `Discard` calls the session's `close()` then the page's `Close()`.
- [ ] **Step 4: Run the package under `-race`** — expected: PASS.
- [ ] **Step 5: Mutation proof:** drop the human/help check from eviction → `…NeverEvictsHumanControlledOrHelpPending` fails; make `Discard` skip `close()` → `…UnblocksWaitingAgent` fails on its timeout with its reason.
- [ ] **Step 6: Commit** — `feat(browser): session registry with cap and eviction`.

---

### Task 4: Page snapshot text

**Files:**
- Create: `backend/pkg/browser/snapshot.go`, `backend/pkg/browser/snapshot_test.go`
- Modify: `backend/pkg/browser/session.go` (replace the placeholder `Element`)

**Interfaces:**
- Produces:

```go
type Element struct {
	NodeID   int64
	Role     string // link | button | input | select | textarea
	Name     string // accessible name or visible text
	Type     string // input type; "" otherwise
	Value    string
	Options  []string // select only
}

type Snapshot struct {
	Text string          // what the agent reads
	Refs map[int]int64   // reference number -> NodeID
}

const maxSnapshotBytes = 32 * 1024

func Render(url, title, pageText string, elements []Element) Snapshot
```

Format, exact: first line `URL: <url>`, second `Title: <title>`, blank line, `## Interactive elements`, one line per element `[<n>] <role> "<name>"` followed by ` value="<value>"` when non-empty and ` options=[a, b]` for a select, numbered from 1 in input order; blank line, `## Page`, then the page text. A page with no elements prints `(none)` under the first heading.

- [ ] **Step 1: Write the failing tests.**

```go
func TestSnapshot_Render_NumbersElementsAndMapsRefs(t *testing.T) {
	s := Render("https://t.example/login", "Sign in", "Welcome", []Element{
		{NodeID: 41, Role: "input", Name: "Email", Type: "email", Value: "a@b.c"},
		{NodeID: 57, Role: "button", Name: "Sign in"},
	})
	want := "URL: https://t.example/login\nTitle: Sign in\n\n## Interactive elements\n" +
		"[1] input \"Email\" value=\"a@b.c\"\n[2] button \"Sign in\"\n\n## Page\nWelcome"
	assert.Equal(t, want, s.Text)
	assert.Equal(t, map[int]int64{1: 41, 2: 57}, s.Refs)
}
```

Plus: `TestSnapshot_Render_OmitsPasswordValue` (an `input` of `Type: "password"`, `Value: "hunter2"` → `s.Text` does not contain `hunter2` and its line is `[1] input "Password"`); `TestSnapshot_Render_PrintsNoneWithoutElements`; `TestSnapshot_Render_TruncatesPageTextAtLimit` (40 000-byte page text → `len(s.Text) <= 32768`, ends with `\n[truncated]`, the elements section is intact); `TestSnapshot_Render_ListsSelectOptions`.

- [ ] **Step 2: Run** — expected: FAIL, `undefined: Render`.
- [ ] **Step 3: Implement `Render`.** Truncate only the page-text section, on a rune boundary.
- [ ] **Step 4: Run** — expected: PASS.
- [ ] **Step 5: Mutation proof:** remove the password check → `…OmitsPasswordValue` fails.
- [ ] **Step 6: Commit** — `feat(browser): text snapshot with element references`.

---

### Task 5: The `web_session` tool and the chromedp driver

**Files:**
- Create: `backend/pkg/browser/cdp.go`, `backend/pkg/browser/cdp_test.go`, `backend/pkg/tools/web_session.go`, `backend/pkg/tools/web_session_test.go`
- Modify: `backend/pkg/tools/args.go`, `registry.go`, `tools.go`, `registry_test.go`, `tools_test.go`, `fixtures_test.go`; `backend/cmd/pentagi/main.go`; `backend/pkg/controller/{flow,assistant}.go`; `backend/go.mod`; `licenses/`; the spec

**Interfaces:**
- Consumes: Tasks 2–4.
- Produces:

```go
// pkg/browser/cdp.go
func NewCDPDriver(ctx context.Context, wsURL string) (Driver, error)

// pkg/tools/registry.go
const WebSessionToolName = "web_session"

// pkg/tools/args.go
type WebSessionAction struct {
	Action  string `json:"action"`  // open|read|click|type|press|select|scroll|back
	Url     string `json:"url"`     // open
	Ref     int    `json:"ref"`     // click|type|select
	Text    string `json:"text"`    // type; value for select
	Key     string `json:"key"`     // press
	DeltaY  int    `json:"delta_y"` // scroll
	Message string `json:"message"`
}

// pkg/tools/tools.go
type BrowserSessions interface {
	Enabled() bool
	Acquire(ctx context.Context, flowID int64) (*browser.Session, error)
	Discard(flowID int64)
}
// on FlowToolsExecutor
SetBrowserSessions(bs BrowserSessions)

// pkg/tools/web_session.go
func NewWebSessionTool(flowID int64, taskID, subtaskID *int64, dataDir string, bs BrowserSessions, scp ScreenshotProvider) Tool
```

Registry facts: `toolsTypeMapping[WebSessionToolName] = EnvironmentToolType`; add to `allowedSummarizingToolsResult`; `getMessageType` → `MsglogTypeBrowser`; `getMessageResultFormat` → `MsglogResultFormatPlain`. Before fixing the tool type, read every use of `GetToolType` and confirm `EnvironmentToolType` carries no behaviour that a stateful, non-terminal tool must not have; if it does, use `SearchNetworkToolType` as `browser` does.

Result text of every action: when the returned `Intervention.Occurred`, a first line `A human operated the browser since your last action.` then `Note: <note>` when non-empty, a blank line; then `Snapshot.Text`. Errors the agent can act on are returned as result text with a nil error, as `browser.go` does through `wrapCommandResult`.

- [ ] **Step 1: Add the doubles** to `pkg/tools/fixtures_test.go`: a `fakeBrowserPage` and `fakeBrowserDriver` implementing the exported `browser.Page` and `browser.Driver` (context-aware, recording calls), and a `BrowserSessions` double that wraps a real `browser.NewManager(fakeBrowserDriver, 10)` and records `Discard` calls. The doubles of `pkg/browser/fixtures_test.go` are not importable from here and no test double is added to a non-test file.
- [ ] **Step 2: Write the failing tests** in `web_session_test.go`, all through `Handle(ctx, "web_session", args)`.

| Test | Asserts |
|---|---|
| `TestWebSession_Handle_OpenReturnsSnapshot` | result begins `URL: https://t.example/` ; page recorded `Navigate` |
| `TestWebSession_Handle_OpenRefusesNonWebSchemes` | table: `file:///etc/passwd`, `chrome://settings`, `javascript:alert(1)`, `data:text/html,x` → result contains `only http and https URLs`, page recorded no `Navigate` |
| `TestWebSession_Handle_ClickUsesNodeOfReference` | after `read`, `click ref=2` → page recorded `Click(57)` |
| `TestWebSession_Handle_StaleReferenceAsksToReadAgain` | `click ref=9` → result contains `read the page again`, no `Click` recorded |
| `TestWebSession_Handle_ReferencesExpireAfterNavigation` | `read`, `open`, then `click ref=1` from the first snapshot's numbering resolves against the new snapshot only |
| `TestWebSession_Handle_PrefixesResultAfterHumanIntervention` | human took and released with note `logged in` → result's first two lines are the fixed sentence and `Note: logged in` |
| `TestWebSession_Handle_BlocksWhileHumanHoldsControl` | no result after 100 ms; result arrives after release |
| `TestWebSession_Handle_StoresScreenshotAfterStateChange` | `click` → `ScreenshotProvider` double received 1 call; `read` → 0 |
| `TestWebSession_Handle_DiscardsSessionOnDriverFailure` | page fails with `io.ErrUnexpectedEOF` → result contains `browser session was lost`; fake `Discard` called with the flow id |
| `TestWebSession_Handle_RejectsUnknownAction` | error text contains `unknown web_session action` |

In `tools_test.go`: `TestTools_GetPentesterExecutor_OffersWebSessionOnlyWhenEnabled` (table over enabled/disabled; assert presence of the name in `Tools()`), and the same for one more executor that has `browser` (`GetAssistantExecutor`). In `registry_test.go`, extend the existing registry guard tests' expectations with the new name.

- [ ] **Step 3: Run** `go test ./pkg/tools/ -run 'TestWebSession_|TestTools_Get.*WebSession' -count=1` — expected: compile failure.
- [ ] **Step 4: Implement the tool**, the args type, the registry entries and `SetBrowserSessions`. In `tools.go`, register `web_session` at each of the eight places `BrowserToolName` is appended today, guarded by `fte.browserSessions != nil && fte.browserSessions.Enabled()`. The tool keeps the last `Snapshot.Refs` per instance and replaces them on every action. Screenshots are saved with the path scheme `browser.go` uses (`saveScreenshotData`) — extract that function for both callers rather than copying it.
- [ ] **Step 5: Run the package under `-race`** — expected: PASS.
- [ ] **Step 6: Write `cdp_test.go`**: `TestCDP_NewPage_NavigatesAndListsElements` and `TestCDP_NewPage_IsolatesCookiesBetweenPages` against an `httptest.Server` page, skipping with `t.Skip("BROWSER_TEST_URL not set")` when that variable is empty. No assertion on the Chromium version.
- [ ] **Step 7: Implement `cdp.go`** — `go get github.com/chromedp/chromedp`. One remote allocator for the driver; `NewPage` creates a browser context and a target with a 1280×800 viewport; `Elements` from the accessibility tree or a DOM walk (builder's choice) filling `Element`; `StartScreencast` via `Page.startScreencast` (JPEG, acknowledging every frame); `Dispatch*` via `Input.dispatchMouseEvent` / `dispatchKeyEvent` / `insertText`; a new window opened by the page is navigated in the existing target instead. Run `./scripts/generate-licenses.sh`.
- [ ] **Step 8: Wire it.** In `cmd/pentagi/main.go`, before `NewFlowController`: build the driver when `cfg.BrowserURL != ""` (a connection failure is logged and leaves the feature disabled, it does not abort the boot), `mgr := browser.NewManager(driver, cfg.BrowserMaxSessions)`. Pass `mgr` into `NewFlowController`; in `controller/flow.go` and `controller/assistant.go` call `executor.SetBrowserSessions(mgr)` next to each `SetScreenshotProvider` (four places).
- [ ] **Step 9: Amend the spec**: in "The agent tool" replace the `request_help` table row and the first paragraph of "Asking for help" so they name the separate tool `web_session_help`, with the one-sentence reason from this plan's File Structure section.
- [ ] **Step 10: Run** `go build ./... && go test ./pkg/tools/ ./pkg/browser/ ./pkg/controller/ -race -count=1` — expected: PASS.
- [ ] **Step 11: Mutation proof:** remove the scheme check → `…RefusesNonWebSchemes` fails; make `read` store a screenshot → `…StoresScreenshotAfterStateChange` fails.
- [ ] **Step 12: Commit** — `feat(tools): web_session tool over a per-flow browser`.

---

### Task 6: Help requests, waiting status and session lifetime

**Files:**
- Modify: `backend/pkg/tools/{web_session,args,registry,tools}.go`, `web_session_test.go`, `tools_test.go`; `backend/pkg/controller/{flow,flows,assistant}.go`, `flow_test.go`, `assistant_test.go`, `flow_finish_test.go`, `fixtures_test.go`

**Interfaces:**
- Consumes: Tasks 2, 3, 5.
- Produces:

```go
// pkg/tools/registry.go
const WebSessionHelpToolName = "web_session_help"

// pkg/tools/args.go
type WebSessionHelp struct {
	Message string `json:"message"` // the reason shown to the human; required
}

// pkg/tools/tools.go
type HelpGate interface {
	// Marks the owner (flow or assistant) waiting; leave restores running.
	EnterWaiting(ctx context.Context) (leave func(), err error)
}
SetHelpGate(g HelpGate) // on FlowToolsExecutor
```

Registry facts: `toolsTypeMapping[WebSessionHelpToolName] = EnvironmentToolType` — **not** `BarrierToolType`; `getMessageType` → `MsglogTypeAsk`. Offered only when `cfg.AskUser` is true, the session provider is enabled and a `HelpGate` is set.

Result text, exact: `A human operated the browser.` then `Note: <note>` when non-empty, blank line, then the current snapshot.

- [ ] **Step 1: Write the failing tool tests** in `web_session_test.go`, through `Handle(ctx, "web_session_help", …)`.

| Test | Asserts |
|---|---|
| `TestWebSession_Handle_HelpWaitsThenReturnsNoteAndSnapshot` | gate double saw `EnterWaiting` once; no result after 100 ms; after `ResolveHelp("solved")` the result's first lines are the fixed sentence and `Note: solved`, followed by `URL: `; `leave` called once |
| `TestWebSession_Handle_HelpLeavesWaitingWhenContextCancelled` | cancel → `errors.Is(err, context.Canceled)`; `leave` called once; session `HelpReason == ""` |
| `TestWebSession_Handle_HelpRequiresMessage` | empty message → error text contains `message is required`; gate not entered |

In `tools_test.go`: `TestTools_GetPentesterExecutor_OffersHelpOnlyWithAskUser` (table: `AskUser` true/false → present/absent) and an assertion that `IsBarrierFunction("web_session_help")` is `false`.

- [ ] **Step 2: Run** — expected: compile failure.
- [ ] **Step 3: Implement** the handler and registration. Confirm by reading `customExecutor.Execute` that no deadline is applied to a handler's context on this path; if one is, stop and raise it.
- [ ] **Step 4: Run the tools package under `-race`** — expected: PASS.
- [ ] **Step 5: Write the failing controller tests.**

| File | Test | Asserts |
|---|---|---|
| `flow_test.go` | `TestFlow_EnterWaiting_SetsWaitingAndRestoresRunning` | status writes recorded by the DB double are `waiting` then, after `leave()`, `running` |
| `flow_test.go` | `TestFlow_EnterWaiting_LeaveDoesNotOverwriteStoppedFlow` | flow context cancelled before `leave()` → no `running` write follows (Review Focus 1) |
| `flow_test.go` | `TestFlow_PutInput_ResolvesPendingHelpInsteadOfQueueing` | with help pending, `PutInput(ctx, "use admin/admin", …)` returns nil, the blocked `RequestHelp` returns that note, and nothing was sent on the worker's input channel |
| `flow_test.go` | `TestFlow_PutInput_QueuesWhenNoHelpPending` | existing behaviour unchanged: input reaches the channel |
| `assistant_test.go` | `TestAssistant_PutInput_ResolvesPendingHelpInsteadOfQueueing` | as for the flow |
| `flow_finish_test.go` | `TestFlowFinish_FinishFlow_DiscardsBrowserSession` | manager double received `Discard(flowID)` |
| `flows_test.go` | `TestFlows_StopFlow_KeepsBrowserSession` | no `Discard` |

- [ ] **Step 6: Implement in the controller.** `flowWorker` and `assistantWorker` each implement `tools.HelpGate` with their own `SetStatus`; register with `executor.SetHelpGate` beside `SetBrowserSessions`. At the top of both `PutInput` methods, after the stopped check: if `mgr.ResolveHelp(flowID, input)` returns true, write the input to the message log the way an ordinary input is logged and return nil. Call `mgr.Discard(flowID)` from the flow finish path and from flow deletion (find deletion in `pkg/server/services/flows.go` and the `deleteFlow` resolver; route it through the controller so there is one place).
- [ ] **Step 7: Run** `go test ./pkg/controller/ ./pkg/tools/ -race -count=1` — expected: PASS.
- [ ] **Step 8: Mutation proof:** remove the `ResolveHelp` branch from `flowWorker.PutInput` → `…ResolvesPendingHelpInsteadOfQueueing` fails; make `leave` write `running` unconditionally → `…DoesNotOverwriteStoppedFlow` fails.
- [ ] **Step 9: Commit** — `feat(controller): human help requests pause the calling agent in place`.

---

### Task 7: GraphQL state

**Files:**
- Modify: `backend/pkg/graph/schema.graphqls`, `backend/gqlgen/gqlgen.yml`, `backend/pkg/graph/{resolver.go,schema.resolvers.go,schema.resolvers_test.go,fixtures_test.go}`, `backend/pkg/controller/flows.go`, `flows_test.go`, `backend/pkg/server/router.go`; generated: `pkg/graph/generated.go`, `pkg/graph/model/models_gen.go`, `pkg/server/docs/`, `frontend/src/graphql/types.ts`; `frontend/graphql-schema.graphql`

**Interfaces:**
- Consumes: `Manager.State`, `Manager.Enabled`, `Manager.SetOnChange`.
- Produces (schema, no descriptions, no comments):

```graphql
type FlowBrowser {
  active: Boolean!
  humanControl: Boolean!
  controllerId: ID
  helpReason: String
}
# added to Flow:      browser: FlowBrowser!
# added to Settings:  browserEnabled: Boolean!
```

`Resolver.Browser *browser.Manager`. In `gqlgen.yml` under `models:` add `Flow: { fields: { browser: { resolver: true } } }`.

- [ ] **Step 1: Edit the schema and `gqlgen.yml`; run gqlgen.** Expected: a new `flowResolver.Browser` stub in `schema.resolvers.go`; `go build ./...` passes after the stub is filled minimally.
- [ ] **Step 2: Write the failing tests** in `schema.resolvers_test.go`, through `resolver.Flow().Browser` and `resolver.Query().Settings`.

| Test | Asserts |
|---|---|
| `TestSchemaResolvers_FlowBrowser_ReportsHelpAndController` | manager state `{Active:true, HumanControl:true, ControllerID:7, HelpReason:"CAPTCHA"}` → `Active true`, `HumanControl true`, `*ControllerID == 7`, `*HelpReason == "CAPTCHA"` |
| `TestSchemaResolvers_FlowBrowser_InactiveWithNilFieldsWhenNoSession` | `Active false`, `ControllerID == nil`, `HelpReason == nil` |
| `TestSchemaResolvers_FlowBrowser_InactiveWhenDisabled` | `Resolver.Browser == nil` → same as above, no panic |
| `TestSchemaResolvers_Settings_BrowserEnabledFollowsManager` | table: nil manager → `false`; enabled manager → `true` |

In `flows_test.go`: `TestFlows_NewFlowController_PublishesFlowUpdatedOnBrowserChange` — invoking the callback the controller registered with `SetOnChange` for flow 5 makes the subscriptions double receive one `FlowUpdated` for flow 5.

- [ ] **Step 3: Run** — expected: FAIL (stub returns nothing useful; callback absent).
- [ ] **Step 4: Implement** the field resolver, `Settings.BrowserEnabled`, and in `NewFlowController` register `mgr.SetOnChange` with a function that loads the flow row and its containers and publishes `FlowUpdated`, as `pkg/server/services/flows.go` does after a patch. Pass `mgr` from `router.NewRouter` into the `Resolver` (add the parameter; update `cmd/pentagi/main.go`).
- [ ] **Step 5: Run** `go test ./pkg/graph/ ./pkg/controller/ -race -count=1` — expected: PASS.
- [ ] **Step 6: Regenerate the rest**: the `swag init` line from CLAUDE.md in `backend/`; add `browser { active humanControl controllerId helpReason }` to `flowFragment` and `browserEnabled` to the settings selection in `frontend/graphql-schema.graphql`; `pnpm run graphql:generate` in `frontend/`. Then `pnpm run typescript` — expected: 0 errors (fix cassettes or fixtures that now lack the fields, in `e2e/mocks/cassettes/base.ts` and `flows.ts`).
- [ ] **Step 7: Mutation proof:** make the resolver ignore `HelpReason` → the first test fails.
- [ ] **Step 8: Commit** all generated outputs together — `feat(graph): browser state on Flow and Settings`.

---

### Task 8: The WebSocket endpoint

**Files:**
- Create: `backend/pkg/server/services/browser.go`, `backend/pkg/server/services/browser_test.go`
- Modify: `backend/pkg/server/router.go`, `backend/pkg/server/services/fixtures_test.go`

**Interfaces:**
- Consumes: `Manager.Get`, `Session.{Subscribe,State,Take,Release,Human,Disconnected,Reconnected}`.
- Produces: `GET /api/v1/flows/:flowID/browser/ws` in the same auth tier as `setFlowsGroup`; `func NewBrowserService(db *gorm.DB, mgr *browser.Manager) *BrowserService`; `func (s *BrowserService) ServeFlowBrowser(c *gin.Context)`.

Access: a caller with `flows.admin` may view and take control of any flow, and takes as admin; otherwise the flow's `user_id` must equal the caller's `uid`, viewing needs `flows.view` and taking control needs `flows.edit`. Disabled manager or unknown flow → 404 before upgrade; no access → 403 before upgrade. Use the same origin check the GraphQL WebSocket upgrade uses.

Wire protocol:
- server → client binary: one JPEG frame per message.
- server → client text: `{"type":"state","active":bool,"url":string,"title":string,"humanControl":bool,"controllerId":number|null,"you":bool,"helpReason":string}` on connect and on every change; `{"type":"error","message":string}`.
- client → server text: `{"type":"take"}`, `{"type":"release","note":string}`, `{"type":"mouse","action":"move|down|up","x":number,"y":number,"button":"left|middle|right"}`, `{"type":"wheel","x":number,"y":number,"deltaX":number,"deltaY":number}`, `{"type":"key","action":"down|up","key":string,"code":string,"modifiers":number}`, `{"type":"text","text":string}`, `{"type":"navigate","url":string}`, `{"type":"back"}`, `{"type":"reload"}`.

A session that does not exist yet is not an error: the socket stays open, sends `active:false`, and attaches when the session appears.

- [ ] **Step 1: Write the failing tests** in `browser_test.go`, against the Gin handler through `httptest.NewServer` and a `gorilla/websocket` client, with a manager over a fake page.

| Test | Asserts |
|---|---|
| `TestBrowser_ServeFlowBrowser_Returns404WhenDisabled` | status 404 |
| `TestBrowser_ServeFlowBrowser_Returns403ForForeignFlow` | status 403 |
| `TestBrowser_ServeFlowBrowser_SendsStateOnConnect` | first text message has `"type":"state"`, `"active":true`, `"you":false` |
| `TestBrowser_ServeFlowBrowser_RelaysFramesAsBinary` | pushed frame `[]byte{0xFF,0xD8,0x01}` arrives as a binary message with those bytes |
| `TestBrowser_ServeFlowBrowser_TakeNeedsEditPrivilege` | viewer with only `flows.view` → `error` message containing `not permitted`; state stays `humanControl:false` |
| `TestBrowser_ServeFlowBrowser_ForwardsInputOnlyFromController` | second client's `mouse` and `release` → `error` messages; fake page recorded nothing from it; first client still `you:true` (Review Focus 3) |
| `TestBrowser_ServeFlowBrowser_NavigateRefusesNonWebSchemes` | controller sends `navigate` `file:///etc/passwd` → `error`; no `Navigate` recorded |
| `TestBrowser_ServeFlowBrowser_ReleaseCarriesNote` | a blocked `RequestHelp` returns `logged in` |
| `TestBrowser_ServeFlowBrowser_DisconnectStartsGrace` | controller closes socket → `HumanControl` false after the 50 ms test grace, not before |
| `TestBrowser_ServeFlowBrowser_NeverLogsInput` | with a logrus test hook at `TraceLevel`, after `text` `"hunter2"` and `key` events no entry's message or fields contain `hunter2` |

- [ ] **Step 2: Run** `go test ./pkg/server/services/ -run TestBrowser_ -count=1` — expected: compile failure.
- [ ] **Step 3: Implement** the service and register the route in `router.go` (`setFlowBrowserGroup`, beside `setFlowFilesGroup`). One reader goroutine and one writer goroutine per connection; the writer owns the socket and drops frames when the client is slow. Share the URL scheme check with `web_session.go` by placing it in `pkg/browser` (`func ValidateURL(raw string) error`) and using it from both.
- [ ] **Step 4: Run under `-race`** — expected: PASS.
- [ ] **Step 5: Mutation proof:** forward input without the controller check → `…ForwardsInputOnlyFromController` fails; add a debug log of the message body → `…NeverLogsInput` fails.
- [ ] **Step 6: Commit** — `feat(server): live browser view and input over WebSocket`.

---

### Task 9: Prompts

**Files:**
- Modify: `backend/pkg/templates/templates.go`, `backend/pkg/templates/validator/testdata.go`, the prompt templates under `backend/pkg/templates/prompts/` that describe tools for agents holding `browser` (start from the four that reference `BrowserToolName`: `assistant.tmpl`, `enricher.tmpl`, `generator.tmpl`, `refiner.tmpl`, and add `pentester.tmpl`, `coder.tmpl`, `installer.tmpl`, `searcher.tmpl` where they enumerate tools); `backend/pkg/providers/{provider,handlers,assistant}.go` where the template variable maps are built
- Test: the existing template tests in `backend/pkg/templates/` and its `validator`

**Interfaces:**
- Produces: template variables `WebSessionToolName`, `WebSessionHelpToolName`, `WebSessionEnabled bool`, `WebSessionHelpEnabled bool`.

- [ ] **Step 1: Extend the existing variable-declaration tests' expectations** (the lists in `templates.go` are checked against the templates) so they fail without the new variables; run `go test ./pkg/templates/... -count=1` — expected: FAIL naming the undeclared variable once a template uses it.
- [ ] **Step 2: Add the variables** to the lists in `templates.go`, to `validator/testdata.go`, and to each map in `pkg/providers` that already sets `BrowserToolName`.
- [ ] **Step 3: Add the guidance**, wrapped in `{{if .WebSessionEnabled}}…{{end}}`, in each template's tool section. Content, in the template's own voice: use `{{.BrowserToolName}}` to read a URL; use `{{.WebSessionToolName}}` when a page must be operated or a login must persist across steps; act on elements by the reference numbers of the latest snapshot. Inside `{{if .WebSessionHelpEnabled}}`: on a CAPTCHA, or a form that needs data not given in the task, call `{{.WebSessionHelpToolName}}` with the reason — never guess or invent the data.
- [ ] **Step 4: Run** `go test ./pkg/templates/... ./pkg/providers/... -count=1` — expected: PASS.
- [ ] **Step 5: Commit** — `feat(prompts): tell agents when to operate the browser and when to ask for help`.

---

### Task 10: The Browser tab

**Files:**
- Create: `frontend/src/features/flows/browser/browser-coordinates.ts`, `browser-coordinates.test.ts`, `use-browser-socket.ts`, `use-browser-socket.test.tsx`, `flow-browser.tsx`, `flow-browser.test.tsx`
- Modify: `frontend/src/features/flows/flow-tabs.tsx`, `frontend/src/hooks/use-flow-tab-detection.ts`, `use-flow-tab-detection.test.tsx`

**Interfaces:**
- Consumes: the wire protocol of Task 8; `flowData.flow.browser` and `settings.browserEnabled` from Task 7.
- Produces:

```ts
// browser-coordinates.ts — canvas is letterboxed (object-fit: contain) over a 1280×800 viewport
export const VIEWPORT = { height: 800, width: 1280 } as const;
export function toViewport(clientX: number, clientY: number, rect: DOMRect): null | { x: number; y: number };

// use-browser-socket.ts
export interface BrowserState {
    active: boolean; controllerId: null | number; helpReason: string;
    humanControl: boolean; title: string; url: string; you: boolean;
}
export function useBrowserSocket(flowId: null | string, enabled: boolean): {
    connected: boolean;
    error: null | string;
    onFrame: (handler: (jpeg: Blob) => void) => () => void;
    send: (message: Record<string, unknown>) => void;
    state: BrowserState | null;
};
```

- [ ] **Step 1: Write the failing coordinate tests.**

```ts
const rect = (w: number, h: number, left = 0, top = 0) => ({ height: h, left, top, width: w }) as DOMRect;
it('maps the centre of an unscaled canvas', () => {
    expect(toViewport(640, 400, rect(1280, 800))).toEqual({ x: 640, y: 400 });
});
it('scales a half-size canvas', () => {
    expect(toViewport(320, 200, rect(640, 400))).toEqual({ x: 640, y: 400 });
});
it('accounts for letterbox bars on a wide container', () => {
    // 1600×800 container: image is 1280 wide, bars of 160 on each side
    expect(toViewport(160, 0, rect(1600, 800))).toEqual({ x: 0, y: 0 });
    expect(toViewport(80, 100, rect(1600, 800))).toBeNull();
});
it('subtracts the canvas offset', () => {
    expect(toViewport(110, 60, rect(1280, 800, 100, 50))).toEqual({ x: 10, y: 10 });
});
```

- [ ] **Step 2: Run** `pnpm run test browser-coordinates` — expected: FAIL, module not found. Implement; run — PASS.
- [ ] **Step 3: Write the failing hook tests** in `use-browser-socket.test.tsx` with a stub `WebSocket` installed on `globalThis`: opens `…/api/v1/flows/42/browser/ws` (ws/wss following `location.protocol`) only when `enabled`; a text `state` message updates `state`; a binary message reaches `onFrame` handlers; `send` is a no-op before open; the socket closes on unmount; after an unexpected close it reconnects (assert a second constructor call using fake timers, no real waiting).
- [ ] **Step 4: Implement the hook**; run — PASS.
- [ ] **Step 5: Write the failing component tests** in `flow-browser.test.tsx`, mocking the hook.

| Case | Asserts |
|---|---|
| no session | text `The agent has not opened a browser in this flow` |
| watching | canvas present; address bar read-only; button `Take control`; pointer events on the canvas send nothing |
| help pending | text `Agent needs help` and the reason; `Take control` click sends `{type:'take'}` |
| in control (`you: true`) | text `You are driving`; `Hand back to agent` sends `{type:'release', note:'done'}` after typing `done` in the note field; a click on the canvas sends `mouse` `down` and `up` with mapped coordinates; a key press sends `key` |
| someone else in control | text `Another user is driving`; no `Take control` unless the viewer is a flow admin |

Add to `use-flow-tab-detection.test.tsx`: `browser` is accepted as a side tab value.

- [ ] **Step 6: Implement.** `flow-browser.tsx` draws each frame with `createImageBitmap` onto a canvas sized 1280×800 and scaled by CSS; when in control the canvas is focusable and forwards pointer, wheel and keyboard events (printable input as `text`, others as `key`), calling `preventDefault` so the app's shortcuts do not fire. Add `'browser'` to `SIDE_TAB_VALUES`; in `flow-tabs.tsx` add the trigger after Screenshots, rendered only when `settings.browserEnabled`, with a dot when `flowData.flow.browser.helpReason` is set, and its `TabsContent`. The socket is opened only while the tab is the active one. Follow the placement rules: everything domain-specific stays under `features/flows/browser/`.
- [ ] **Step 7: Run** `pnpm run test && pnpm run typescript && pnpm run lint && pnpm run prettier` — expected: all pass, 0 warnings.
- [ ] **Step 8: Commit** — `feat(frontend): Browser tab with live view and takeover`.

---

### Task 11: End-to-end, installer and documentation

**Files:**
- Create: a mock-tier spec under `frontend/e2e/specs/` named after the route it covers, following the naming of its neighbours
- Modify: `frontend/e2e/mocks/cassettes/{base,flows}.ts` and the mock harness where WebSockets are answered; `frontend/e2e/routes.ts` if the route manifest requires it; `backend/cmd/installer/wizard/` (controller config, `GetVar`/`SetVar`, locale strings, a form modelled on `models/scraper_form.go`, registry entry) with tests in the matching `_test.go` files; `README.md`, `backend/docs/config.md`, `backend/docs/flow_execution.md`, `CLAUDE.md`

- [ ] **Step 1: Read `frontend/docs/e2e.md`** for how the mock tier answers `graphql-ws`, then add a cassette that serves the browser socket: one `state` message (`active:true`, `helpReason:"CAPTCHA on login form"`), one small JPEG frame, and a `state` with `you:true` in answer to `take`.
- [ ] **Step 2: Write the spec**: with `browserEnabled: true` the Browser tab is visible and shows the help banner; `Take control` switches to `You are driving`; `Hand back to agent` sends a `release`. With `browserEnabled: false` the tab is absent.
- [ ] **Step 3: Run** `pnpm run e2e` and read `e2e/test-results/.last-run.json` — expected: `"status": "passed"`. Also run the e2e unit gates (`pnpm run test`) since they check the route manifest and cassettes.
- [ ] **Step 4: Installer.** Add a "Browser session" screen that sets `BROWSER_URL` (default `ws://browser:9222` when enabled, empty when disabled), `BROWSER_IMAGE` and `BROWSER_MAX_SESSIONS`, mirroring the scraper screen. Add table rows to the existing tests of each file touched (`TestController_…`, form tests) rather than new files. Run `go generate ./cmd/installer/files/ && go test ./cmd/installer/... -race -count=1` — expected: PASS.
- [ ] **Step 5: Documentation**, each paragraph one line: a "Browser session" subsection in `README.md` beside "Scraper Access" (what it is, the three variables, that the port is not published and why, how takeover works); the tool and the waiting behaviour in `backend/docs/flow_execution.md`; in `CLAUDE.md` a `pkg/browser/` row in the backend package table and `browser` in the frontend feature list.
- [ ] **Step 6: Full gates.** `backend/`: `go build ./... && go test ./... -race -count=1 && golangci-lint run --timeout=5m`. `frontend/`: `pnpm run build && pnpm run lint && pnpm run test`. Expected: all green. If `PENTAGI_TEST_DSN` is available, also run the postgres tier from CLAUDE.md to confirm nothing regressed; this plan adds nothing to it.
- [ ] **Step 7: Live check**, if Docker is available: `docker compose up -d`, start a flow that must log in to a test page, watch the tab, take control, hand back, confirm the agent continues on the same page. Record what was and was not exercised.
- [ ] **Step 8: Commit** — `feat(browser): installer screen, e2e coverage and docs`.
