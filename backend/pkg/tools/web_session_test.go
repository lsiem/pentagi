package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	webbrowser "pentagi/pkg/browser"
)

const webSessionFlowID = int64(9)

type webSessionRig struct {
	tool     Tool
	page     *fakeBrowserPage
	sessions *recordingBrowserSessions
	scp      *browserScreenshotRecorder
	gate     *recordingHelpGate
	dataDir  string
}

func newWebSessionRig(t *testing.T) *webSessionRig {
	t.Helper()
	page := &fakeBrowserPage{
		url:   "https://t.example/",
		title: "Start",
		elements: map[string][]webbrowser.Element{
			"https://t.example/": {
				{NodeID: 41, Role: "link", Name: "Home"},
				{NodeID: 57, Role: "button", Name: "Sign in"},
			},
			"https://t.example/next": {
				{NodeID: 88, Role: "button", Name: "Continue"},
			},
		},
	}
	sessions := newRecordingBrowserSessions(page)
	scp := &browserScreenshotRecorder{}
	gate := &recordingHelpGate{}
	dataDir := t.TempDir()
	task, subtask := int64(3), int64(5)
	return &webSessionRig{
		tool:     NewWebSessionTool(webSessionFlowID, &task, &subtask, dataDir, sessions, scp, gate),
		page:     page,
		sessions: sessions,
		scp:      scp,
		gate:     gate,
		dataDir:  dataDir,
	}
}

func (r *webSessionRig) handle(t *testing.T, args map[string]any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := r.tool.Handle(ctx, WebSessionToolName, mustJSON(args))
	if err != nil {
		t.Fatalf("Handle(%v) error = %v", args, err)
	}
	return result
}

func (r *webSessionRig) session(t *testing.T) *webbrowser.Session {
	t.Helper()
	s, err := r.sessions.Acquire(t.Context(), webSessionFlowID)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	return s
}

func TestWebSession_Handle_OpenReturnsSnapshot(t *testing.T) {
	rig := newWebSessionRig(t)

	result := rig.handle(t, map[string]any{"action": "open", "url": "https://t.example/", "message": "m"})

	if !strings.HasPrefix(result, "URL: https://t.example/\n") {
		t.Errorf("result = %q, want it to begin with the page URL", result)
	}
	if !strings.Contains(result, `[2] button "Sign in"`) {
		t.Errorf("result = %q, want the page's elements with their references", result)
	}
	if calls := rig.page.Calls(); !slices.Contains(calls, "Navigate https://t.example/") {
		t.Errorf("page calls = %v, want a navigation to https://t.example/", calls)
	}
}

func TestWebSession_Handle_OpenRefusesNonWebSchemes(t *testing.T) {
	for _, url := range []string{"file:///etc/passwd", "chrome://settings", "javascript:alert(1)", "data:text/html,x"} {
		t.Run(url, func(t *testing.T) {
			rig := newWebSessionRig(t)

			result := rig.handle(t, map[string]any{"action": "open", "url": url, "message": "m"})

			if !strings.Contains(result, "only http and https URLs") {
				t.Errorf("result = %q, want the refusal of a non-web URL", result)
			}
			for _, call := range rig.page.Calls() {
				if strings.HasPrefix(call, "Navigate") {
					t.Errorf("page recorded %q, want no navigation", call)
				}
			}
		})
	}
}

func TestWebSession_Handle_ClickUsesNodeOfReference(t *testing.T) {
	rig := newWebSessionRig(t)
	rig.handle(t, map[string]any{"action": "read", "message": "m"})

	rig.handle(t, map[string]any{"action": "click", "ref": 2, "message": "m"})

	if calls := rig.page.Calls(); !slices.Contains(calls, "Click 57") {
		t.Errorf("page calls = %v, want Click 57", calls)
	}
}

func TestWebSession_Handle_StaleReferenceAsksToReadAgain(t *testing.T) {
	rig := newWebSessionRig(t)
	rig.handle(t, map[string]any{"action": "read", "message": "m"})

	result := rig.handle(t, map[string]any{"action": "click", "ref": 9, "message": "m"})

	if !strings.Contains(result, "read the page again") {
		t.Errorf("result = %q, want it to ask for a fresh read", result)
	}
	for _, call := range rig.page.Calls() {
		if strings.HasPrefix(call, "Click") {
			t.Errorf("page recorded %q, want no click", call)
		}
	}
}

func TestWebSession_Handle_ReferencesExpireAfterNavigation(t *testing.T) {
	rig := newWebSessionRig(t)
	rig.handle(t, map[string]any{"action": "read", "message": "m"})
	rig.handle(t, map[string]any{"action": "open", "url": "https://t.example/next", "message": "m"})

	rig.handle(t, map[string]any{"action": "click", "ref": 1, "message": "m"})

	calls := rig.page.Calls()
	if !slices.Contains(calls, "Click 88") {
		t.Errorf("page calls = %v, want Click 88 from the new page", calls)
	}
	if slices.Contains(calls, "Click 41") {
		t.Errorf("page calls = %v, want no click on the first page's element", calls)
	}
}

func TestWebSession_Handle_RefusesReferencesReadBeforeThePageChanged(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, rig *webSessionRig)
	}{
		{"a human took control and navigated", func(t *testing.T, rig *webSessionRig) {
			s := rig.session(t)
			if err := s.Take(7, false); err != nil {
				t.Fatalf("Take() error = %v", err)
			}
			err := s.Human(t.Context(), 7, func(p webbrowser.Page) error {
				return p.Navigate(t.Context(), "https://t.example/next")
			})
			if err != nil {
				t.Fatalf("Human() error = %v", err)
			}
			if err := s.Release(7, ""); err != nil {
				t.Fatalf("Release() error = %v", err)
			}
		}},
		{"another tool instance navigated", func(t *testing.T, rig *webSessionRig) {
			task, subtask := int64(3), int64(6)
			other := NewWebSessionTool(webSessionFlowID, &task, &subtask, rig.dataDir, rig.sessions, rig.scp, rig.gate)
			args := mustJSON(map[string]any{"action": "open", "url": "https://t.example/next", "message": "m"})
			if _, err := other.Handle(t.Context(), WebSessionToolName, args); err != nil {
				t.Fatalf("Handle() error = %v", err)
			}
		}},
		{"another tool instance scrolled", func(t *testing.T, rig *webSessionRig) {
			task, subtask := int64(3), int64(6)
			other := NewWebSessionTool(webSessionFlowID, &task, &subtask, rig.dataDir, rig.sessions, rig.scp, rig.gate)
			args := mustJSON(map[string]any{"action": "scroll", "delta_y": 400, "message": "m"})
			if _, err := other.Handle(t.Context(), WebSessionToolName, args); err != nil {
				t.Fatalf("Handle() error = %v", err)
			}
		}},
		{"the page navigated on its own", func(t *testing.T, rig *webSessionRig) {
			if err := rig.page.Navigate(t.Context(), "https://t.example/next"); err != nil {
				t.Fatalf("Navigate() error = %v", err)
			}
		}},
		{"the session was replaced", func(t *testing.T, rig *webSessionRig) {
			rig.sessions.Discard(webSessionFlowID)
			rig.page.mu.Lock()
			rig.page.url = "https://t.example/next"
			rig.page.mu.Unlock()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWebSessionRig(t)
			rig.handle(t, map[string]any{"action": "read", "message": "m"})
			tc.change(t, rig)

			result := rig.handle(t, map[string]any{"action": "click", "ref": 1, "message": "m"})

			if !strings.Contains(result, "Read the page again") {
				t.Errorf("result = %q, want it to ask for a fresh read", result)
			}
			for _, call := range rig.page.Calls() {
				if strings.HasPrefix(call, "Click") {
					t.Errorf("page recorded %q, want no click on a reference from the old page", call)
				}
			}
			again := rig.handle(t, map[string]any{"action": "click", "ref": 1, "message": "m"})
			if !strings.Contains(again, "is not on the current page") {
				t.Errorf("second click result = %q, want the references cleared", again)
			}
		})
	}
}

func TestWebSession_Handle_PrefixesResultAfterHumanIntervention(t *testing.T) {
	rig := newWebSessionRig(t)
	s := rig.session(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take() error = %v", err)
	}
	if err := s.Release(7, "logged in"); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	result := rig.handle(t, map[string]any{"action": "read", "message": "m"})

	lines := strings.Split(result, "\n")
	if len(lines) < 4 {
		t.Fatalf("result = %q, want a prefix and a snapshot", result)
	}
	want := []string{"A human operated the browser since your last action.", "Note: logged in", "", "URL: https://t.example/"}
	if got := lines[:4]; !slices.Equal(got, want) {
		t.Errorf("result begins %q, want %q", got, want)
	}

	again := rig.handle(t, map[string]any{"action": "read", "message": "m"})
	if !strings.HasPrefix(again, "URL: ") {
		t.Errorf("next result = %q, want no prefix once reported", again)
	}
}

func TestWebSession_Handle_BlocksWhileHumanHoldsControl(t *testing.T) {
	rig := newWebSessionRig(t)
	s := rig.session(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type outcome struct {
		result string
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := rig.tool.Handle(ctx, WebSessionToolName, mustJSON(map[string]any{"action": "read", "message": "m"}))
		done <- outcome{result, err}
	}()

	select {
	case got := <-done:
		t.Fatalf("Handle returned %q, %v while a human held control", got.result, got.err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := s.Release(7, ""); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("Handle error = %v", got.err)
		}
		if !strings.HasPrefix(got.result, "A human operated the browser since your last action.\n\nURL: ") {
			t.Errorf("result = %q, want the intervention line then the snapshot", got.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handle did not return after the human released control")
	}
}

func TestWebSession_Handle_StoresScreenshotAfterStateChange(t *testing.T) {
	rig := newWebSessionRig(t)

	rig.handle(t, map[string]any{"action": "read", "message": "m"})
	if rig.scp.calls != 0 {
		t.Fatalf("PutScreenshot() calls after read = %d, want 0", rig.scp.calls)
	}

	rig.handle(t, map[string]any{"action": "click", "ref": 2, "message": "m"})

	if rig.scp.calls != 1 {
		t.Fatalf("PutScreenshot() calls after click = %d, want 1", rig.scp.calls)
	}
	if rig.scp.lastURL != "https://t.example/" {
		t.Errorf("PutScreenshot() url = %q, want https://t.example/", rig.scp.lastURL)
	}
	if deref(rig.scp.lastTask) != 3 || deref(rig.scp.lastSub) != 5 {
		t.Errorf("PutScreenshot() task/subtask = %d/%d, want 3/5", deref(rig.scp.lastTask), deref(rig.scp.lastSub))
	}
	saved, err := os.ReadFile(filepath.Join(rig.dataDir, "screenshots", "flow-9", rig.scp.lastName))
	if err != nil {
		t.Fatalf("the registered screenshot is not on disk: %v", err)
	}
	if string(saved) != "\x89PNG" {
		t.Errorf("the screenshot on disk = %q, want the page's PNG", saved)
	}
}

func TestWebSession_Handle_DiscardsSessionOnlyWhenPageIsLost(t *testing.T) {
	tests := []struct {
		name          string
		failWith      error
		shotErr       error
		wantLost      bool
		wantDiscarded []int64
	}{
		{"connection cut", io.ErrUnexpectedEOF, nil, true, []int64{9}},
		{"driver reports a lost page", fmt.Errorf("%w: target detached", webbrowser.ErrPageLost), nil, true, []int64{9}},
		{"screenshot finds the page lost", nil, fmt.Errorf("%w: target detached", webbrowser.ErrPageLost), true, []int64{9}},
		{"session already closed", webbrowser.ErrSessionClosed, nil, true, nil},
		{"screenshot fails otherwise", nil, errors.New("capture failed"), false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newWebSessionRig(t)
			rig.handle(t, map[string]any{"action": "read", "message": "m"})
			rig.page.mu.Lock()
			rig.page.failWith, rig.page.shotErr = tt.failWith, tt.shotErr
			rig.page.mu.Unlock()

			result := rig.handle(t, map[string]any{"action": "click", "ref": 1, "message": "m"})

			if got := strings.Contains(result, "browser session was lost"); got != tt.wantLost {
				t.Errorf("result = %q, reports a lost session = %v, want %v", result, got, tt.wantLost)
			}
			if got := rig.sessions.Discarded(); !slices.Equal(got, tt.wantDiscarded) {
				t.Errorf("Discard() calls = %v, want %v", got, tt.wantDiscarded)
			}
		})
	}
}

func TestWebSession_Handle_RejectsUnknownAction(t *testing.T) {
	rig := newWebSessionRig(t)

	_, err := rig.tool.Handle(t.Context(), WebSessionToolName, json.RawMessage(`{"action":"dance","message":"m"}`))

	if err == nil || !strings.Contains(err.Error(), "unknown web_session action") {
		t.Errorf("Handle error = %v, want it to name the unknown web_session action", err)
	}
}

type webSessionOutcome struct {
	result string
	err    error
}

func (r *webSessionRig) askForHelp(ctx context.Context, message string) <-chan webSessionOutcome {
	done := make(chan webSessionOutcome, 1)
	go func() {
		result, err := r.tool.Handle(ctx, WebSessionHelpToolName, mustJSON(map[string]any{"message": message}))
		done <- webSessionOutcome{result, err}
	}()
	return done
}

func (r *webSessionRig) waitForHelpReason(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for r.sessions.State(webSessionFlowID).HelpReason != want {
		select {
		case <-deadline:
			t.Fatalf("help reason = %q, want %q", r.sessions.State(webSessionFlowID).HelpReason, want)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestWebSession_Handle_HelpWaitsThenReturnsNoteAndSnapshot(t *testing.T) {
	rig := newWebSessionRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	done := rig.askForHelp(ctx, "solve the captcha")

	select {
	case got := <-done:
		t.Fatalf("Handle returned %q, %v before a human answered", got.result, got.err)
	case <-time.After(100 * time.Millisecond):
	}
	rig.waitForHelpReason(t, "solve the captcha")
	if !rig.sessions.ResolveHelp(webSessionFlowID, "flow", "solved") {
		t.Fatal("ResolveHelp() = false, want the pending request answered")
	}

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("Handle error = %v", got.err)
		}
		lines := strings.Split(got.result, "\n")
		if len(lines) < 4 {
			t.Fatalf("result = %q, want the help lines and a snapshot", got.result)
		}
		if want := []string{"A human operated the browser.", "Note: solved", ""}; !slices.Equal(lines[:3], want) {
			t.Errorf("result begins %q, want %q", lines[:3], want)
		}
		if !strings.HasPrefix(lines[3], "URL: ") {
			t.Errorf("result line 4 = %q, want the snapshot to begin with the URL", lines[3])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handle did not return after the help request was answered")
	}
	if entered, left := rig.gate.counts(); entered != 1 || left != 1 {
		t.Errorf("gate entered/left = %d/%d, want 1/1", entered, left)
	}
}

func TestWebSession_Handle_HelpLeavesWaitingWhenContextCancelled(t *testing.T) {
	rig := newWebSessionRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := rig.askForHelp(ctx, "solve the captcha")
	rig.waitForHelpReason(t, "solve the captcha")
	cancel()

	select {
	case got := <-done:
		if !errors.Is(got.err, context.Canceled) {
			t.Errorf("Handle error = %v, want context.Canceled", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handle did not return after its context was cancelled")
	}
	if _, left := rig.gate.counts(); left != 1 {
		t.Errorf("gate left = %d, want 1", left)
	}
	if reason := rig.sessions.State(webSessionFlowID).HelpReason; reason != "" {
		t.Errorf("help reason = %q, want the request withdrawn", reason)
	}
}

func TestWebSession_Handle_HelpRequiresMessage(t *testing.T) {
	rig := newWebSessionRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	_, err := rig.tool.Handle(ctx, WebSessionHelpToolName, json.RawMessage(`{"message":"  "}`))

	if err == nil || !strings.Contains(err.Error(), "message is required") {
		t.Errorf("Handle error = %v, want it to say the message is required", err)
	}
	if entered, _ := rig.gate.counts(); entered != 0 {
		t.Errorf("gate entered = %d, want 0", entered)
	}
}

func webSessionRef(t *testing.T, snapshot, role, name string) int {
	t.Helper()
	m := regexp.MustCompile(`\[(\d+)\] ` + role + ` "` + regexp.QuoteMeta(name) + `"`).FindStringSubmatch(snapshot)
	if m == nil {
		t.Fatalf("no %s %q in snapshot:\n%s", role, name, snapshot)
	}
	ref, _ := strconv.Atoi(m[1])
	return ref
}

func TestWebSession_Handle_SignsInThroughARealBrowser(t *testing.T) {
	wsURL := os.Getenv("BROWSER_TEST_URL")
	if wsURL == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("BROWSER_TEST_URL must be set in CI, or the real-Chromium tests never run")
		}
		t.Skip("BROWSER_TEST_URL not set")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Sign in</title>
<form action="/welcome"><label for="user">User</label><input id="user" name="user">
<button type="submit">Sign in</button></form>`)
	})
	mux.HandleFunc("/welcome", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<!doctype html><title>Welcome</title><p>Signed in as %s</p>`,
			html.EscapeString(r.URL.Query().Get("user")))
	})
	site := newNonLoopbackServer(t, mux)

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	driver, err := webbrowser.NewCDPDriver(wsURL)
	if err != nil {
		t.Fatalf("NewCDPDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	manager := webbrowser.NewManager(driver, 2)
	t.Cleanup(func() { manager.Discard(webSessionFlowID) })
	task, subtask := int64(3), int64(5)
	tool := NewWebSessionTool(webSessionFlowID, &task, &subtask, t.TempDir(), manager,
		&browserScreenshotRecorder{}, &recordingHelpGate{})

	handle := func(args map[string]any) string {
		t.Helper()
		result, err := tool.Handle(ctx, WebSessionToolName, mustJSON(args))
		if err != nil {
			t.Fatalf("Handle(%v) error = %v", args, err)
		}
		return result
	}

	opened := handle(map[string]any{"action": "open", "url": site.URL + "/", "message": "open the sign-in page"})
	user := webSessionRef(t, opened, "input", "User")
	signIn := webSessionRef(t, opened, "button", "Sign in")

	typed := handle(map[string]any{"action": "type", "ref": user, "text": "alice", "message": "enter the user"})
	if !strings.Contains(typed, `"User" value="alice"`) {
		t.Errorf("after typing, snapshot = %q, want the field to hold alice", typed)
	}

	result := handle(map[string]any{"action": "click", "ref": signIn, "message": "submit the form"})
	deadline := time.After(10 * time.Second)
	for !strings.Contains(result, "Signed in as alice") {
		select {
		case <-deadline:
			t.Fatalf("the result page never showed the signed-in user; last snapshot:\n%s", result)
		case <-time.After(200 * time.Millisecond):
		}
		result = handle(map[string]any{"action": "read", "message": "read the result page"})
	}
	if !strings.Contains(result, "URL: "+site.URL+"/welcome?user=alice\n") {
		t.Errorf("result page snapshot = %q, want the submitted form's URL", result)
	}
}

// The tool refuses loopback URLs, so the site listens on an address the browser reaches otherwise.
func newNonLoopbackServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("InterfaceAddrs() error = %v", err)
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() || ipNet.IP.To4() == nil {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(ipNet.IP.String(), "0"))
		if err != nil {
			continue
		}
		site := httptest.NewUnstartedServer(handler)
		site.Listener = ln
		site.Start()
		t.Cleanup(site.Close)
		return site
	}
	t.Skip("no non-loopback IPv4 address to serve the test site on")
	return nil
}
