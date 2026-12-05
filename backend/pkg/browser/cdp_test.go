package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const cdpTestForm = `<!doctype html>
<html><head><title>Sign in</title></head><body>
<p>Welcome to the test site.</p>
<a href="/next">Next page</a>
<form onsubmit="document.title = 'submitted ' + document.getElementById('user').value; return false">
<label for="user">User</label><input id="user" name="user">
<input id="pass" TYPE="PASSWORD" aria-label="Password" value="hunter2">
<select id="role" aria-label="Role"><option value="r">Reader</option><option value="w">Writer</option></select>
<button type="button" onclick="document.title = 'clicked'">Sign in</button>
<div style="display:none"><button>Hidden</button></div>
</form>
<button onclick="window.open('/next')">Pop up</button>
<script>document.getElementById('role').onchange = e => document.title = 'role ' + e.target.value</script>
</body></html>`

// Detaches the element under operation and outlives the deadline: only an unreleased object keeps it.
const cdpTestTrap = `<!doctype html><title>Trap</title>
<button id="b">Trapped</button>
<select id="s" aria-label="Choice"><option value="x">X</option></select>
<script>
const spring = el => {
	el.remove();
	window.ref = new WeakRef(el);
	const until = Date.now() + 800;
	while (Date.now() < until) {}
};
document.getElementById('b').getAttribute = function(name) {
	if (!window.ref) spring(this);
	return Element.prototype.getAttribute.call(this, name);
};
document.getElementById('s').onchange = e => spring(e.target);
</script>`

func newCDPTestSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, cdpTestForm)
	})
	mux.HandleFunc("/next", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Next</title><p>Second page</p>`)
	})
	mux.HandleFunc("/cookie", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("set") != "" {
			http.SetCookie(w, &http.Cookie{Name: "seen", Value: r.URL.Query().Get("set"), Path: "/"})
		}
		w.Header().Set("Content-Type", "text/html")
		cookie := "none"
		if c, err := r.Cookie("seen"); err == nil {
			cookie = c.Value
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><title>cookie %s</title>`, cookie)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Log in</title>
<form action="/welcome"><input name="user" aria-label="User"><button type="submit">Log in</button></form>`)
	})
	mux.HandleFunc("/welcome", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Welcome</title><p>Signed in</p>`)
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Keys</title>
<input id="code" aria-label="Code" onkeydown="document.title = 'keydown ' + event.key">
<input type="checkbox" id="agree" aria-label="Agree">
<script>document.getElementById(location.hash === '#agree' ? 'agree' : 'code').focus()</script>`)
	})
	mux.HandleFunc("/to", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("url"), http.StatusFound)
	})
	mux.HandleFunc("/trap", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, cdpTestTrap)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newCDPTestDriver(t *testing.T) Driver {
	t.Helper()
	wsURL := os.Getenv("BROWSER_TEST_URL")
	if wsURL == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("BROWSER_TEST_URL must be set in CI, or the real-Chromium tests never run")
		}
		t.Skip("BROWSER_TEST_URL not set")
	}
	driver, err := NewCDPDriver(wsURL)
	if err != nil {
		t.Fatalf("NewCDPDriver() error = %v", err)
	}
	t.Cleanup(func() {
		if err := driver.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return driver
}

func newCDPTestPage(t *testing.T, driver Driver) (Page, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	page, err := driver.NewPage(ctx)
	if err != nil {
		t.Fatalf("NewPage() error = %v", err)
	}
	t.Cleanup(func() {
		if err := page.Close(); err != nil {
			t.Errorf("page Close() error = %v", err)
		}
	})
	return page, ctx
}

func cdpElement(t *testing.T, elements []Element, name string) Element {
	t.Helper()
	i := slices.IndexFunc(elements, func(el Element) bool { return el.Name == name })
	if i < 0 {
		t.Fatalf("no element named %q among %+v", name, elements)
	}
	return elements[i]
}

func cdpAwaitTitle(t *testing.T, ctx context.Context, page Page, want string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		_, title, err := page.Location(ctx)
		if err != nil {
			t.Fatalf("Location() error = %v", err)
		}
		if title == want {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("page title = %q, want %q", title, want)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestCDP_NewCDPDriver_ConnectsOnFirstPage(t *testing.T) {
	driver, err := NewCDPDriver("ws://127.0.0.1:1")
	if err != nil {
		t.Fatalf("NewCDPDriver() error = %v, want the connection left to the first page", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	_, err = driver.NewPage(ctx)

	if err == nil || !strings.Contains(err.Error(), "failed to connect to the browser") {
		t.Errorf("NewPage() error = %v, want the failed connection", err)
	}
}

func TestCDP_NewPage_NavigatesAndListsElements(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))

	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	url, title, err := page.Location(ctx)
	if err != nil {
		t.Fatalf("Location() error = %v", err)
	}
	if url != site.URL+"/" || title != "Sign in" {
		t.Errorf("Location() = %q, %q, want %q, %q", url, title, site.URL+"/", "Sign in")
	}

	elements, text, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}
	if !strings.Contains(text, "Welcome to the test site.") {
		t.Errorf("page text = %q, want the paragraph", text)
	}
	type shape struct{ Role, Name, Type, Value, Options string }
	var got []shape
	for _, el := range elements {
		if el.NodeID == 0 {
			t.Errorf("element %q has no node id", el.Name)
		}
		got = append(got, shape{el.Role, el.Name, el.Type, el.Value, strings.Join(el.Options, "|")})
	}
	want := []shape{
		{Role: "link", Name: "Next page"},
		{Role: "input", Name: "User", Type: "text"},
		{Role: "input", Name: "Password", Type: "password", Value: "hunter2"},
		{Role: "select", Name: "Role", Value: "Reader", Options: "Reader|Writer"},
		{Role: "button", Name: "Sign in"},
		{Role: "button", Name: "Pop up"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Elements() =\n%+v\nwant\n%+v", got, want)
	}
}

func TestCDP_NewPage_BlocksTheBrowsersDebugEndpoint(t *testing.T) {
	site := newCDPTestSite(t)
	driver := newCDPTestDriver(t)
	endpoint, err := url.Parse(os.Getenv("BROWSER_TEST_URL"))
	if err != nil {
		t.Fatalf("BROWSER_TEST_URL: %v", err)
	}
	list := "http://" + endpoint.Host + "/json/list"
	localhost := "http://localhost:" + endpoint.Port() + "/json/list"

	for _, target := range []string{list, localhost, site.URL + "/to?url=" + url.QueryEscape(list)} {
		t.Run(target, func(t *testing.T) {
			page, ctx := newCDPTestPage(t, driver)
			_ = page.Navigate(ctx, target)

			_, text, err := page.Elements(ctx)
			if err != nil {
				t.Fatalf("Elements() error = %v", err)
			}
			if strings.Contains(text, "webSocketDebuggerUrl") {
				t.Errorf("the page read the browser's target list: %.200q", text)
			}
		})
	}
}

func TestCDP_Navigations_CountsMainFrameDocuments(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	before := page.Navigations()

	if err := page.Navigate(ctx, site.URL+"/next"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	if err := page.Back(ctx); err != nil {
		t.Fatalf("Back() error = %v", err)
	}

	if got := page.Navigations() - before; got != 2 {
		t.Errorf("Navigations() grew by %d, want 2", got)
	}
}

func TestCDP_NewPage_IsolatesCookiesBetweenPages(t *testing.T) {
	site := newCDPTestSite(t)
	driver := newCDPTestDriver(t)
	first, ctx := newCDPTestPage(t, driver)
	second, _ := newCDPTestPage(t, driver)

	if err := first.Navigate(ctx, site.URL+"/cookie?set=first"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	if err := first.Navigate(ctx, site.URL+"/cookie"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	cdpAwaitTitle(t, ctx, first, "cookie first")

	if err := second.Navigate(ctx, site.URL+"/cookie"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	cdpAwaitTitle(t, ctx, second, "cookie none")
}

func cdpFormPage(t *testing.T) (Page, context.Context, []Element) {
	t.Helper()
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	elements, _, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}
	return page, ctx, elements
}

func cdpValueOf(t *testing.T, ctx context.Context, page Page, name string) string {
	t.Helper()
	elements, _, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}
	return cdpElement(t, elements, name).Value
}

func TestCDP_Click_PressesTheElementOfNodeID(t *testing.T) {
	page, ctx, elements := cdpFormPage(t)

	if err := page.Click(ctx, cdpElement(t, elements, "Sign in").NodeID); err != nil {
		t.Fatalf("Click() error = %v", err)
	}

	cdpAwaitTitle(t, ctx, page, "clicked")
}

func TestCDP_Select_ChoosesOptionByVisibleText(t *testing.T) {
	page, ctx, elements := cdpFormPage(t)

	if err := page.Select(ctx, cdpElement(t, elements, "Role").NodeID, "Writer"); err != nil {
		t.Fatalf("Select() error = %v", err)
	}

	cdpAwaitTitle(t, ctx, page, "role w")
}

func TestCDP_Type_ReplacesTheTextOfNodeID(t *testing.T) {
	page, ctx, elements := cdpFormPage(t)

	if err := page.Type(ctx, cdpElement(t, elements, "Password").NodeID, "s3cret"); err != nil {
		t.Fatalf("Type() error = %v", err)
	}

	if got := cdpValueOf(t, ctx, page, "Password"); got != "s3cret" {
		t.Errorf("Password value = %q, want %q", got, "s3cret")
	}
}

func TestCDP_Press_EnterSubmitsTheFocusedForm(t *testing.T) {
	page, ctx, elements := cdpFormPage(t)
	if err := page.Type(ctx, cdpElement(t, elements, "User").NodeID, "alice"); err != nil {
		t.Fatalf("Type() error = %v", err)
	}

	if err := page.Press(ctx, "Enter"); err != nil {
		t.Fatalf("Press() error = %v", err)
	}

	cdpAwaitTitle(t, ctx, page, "submitted alice")
}

func cdpLoginPage(t *testing.T) (Page, context.Context, []Element) {
	t.Helper()
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/login"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	elements, _, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}
	return page, ctx, elements
}

// The screenshot goes first: it is what hangs when an input returns before its navigation loaded.
func cdpAssertLanded(t *testing.T, ctx context.Context, page Page, inputStart time.Time) {
	t.Helper()
	if took := time.Since(inputStart); took > 10*time.Second {
		t.Errorf("the input took %v, want it to return when the page has loaded", took)
	}
	shotCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := page.Screenshot(shotCtx); err != nil {
		t.Errorf("Screenshot() after the navigation error = %v", err)
	}
	if _, title, err := page.Location(ctx); err != nil || title != "Welcome" {
		t.Errorf("Location() title = %q, %v; want the page the form led to", title, err)
	}
}

func TestCDP_Click_WaitsForTheNavigationItStarts(t *testing.T) {
	page, ctx, elements := cdpLoginPage(t)

	start := time.Now()
	if err := page.Click(ctx, cdpElement(t, elements, "Log in").NodeID); err != nil {
		t.Fatalf("Click() error = %v", err)
	}

	cdpAssertLanded(t, ctx, page, start)
}

func TestCDP_Press_WaitsForTheNavigationItStarts(t *testing.T) {
	page, ctx, elements := cdpLoginPage(t)
	if err := page.Type(ctx, cdpElement(t, elements, "User").NodeID, "alice"); err != nil {
		t.Fatalf("Type() error = %v", err)
	}

	start := time.Now()
	if err := page.Press(ctx, "Enter"); err != nil {
		t.Fatalf("Press() error = %v", err)
	}

	cdpAssertLanded(t, ctx, page, start)
}

func TestCDP_Screenshot_ReturnsPNG(t *testing.T) {
	page, ctx, _ := cdpFormPage(t)

	png, err := page.Screenshot(ctx)
	if err != nil {
		t.Fatalf("Screenshot() error = %v", err)
	}

	if !strings.HasPrefix(string(png), "\x89PNG") {
		t.Errorf("Screenshot() is not a PNG: % x", png[:min(len(png), 8)])
	}
}

func TestCDP_InsertText_TypesIntoTheFocusedElement(t *testing.T) {
	page, ctx, elements := cdpFormPage(t)
	if err := page.Click(ctx, cdpElement(t, elements, "User").NodeID); err != nil {
		t.Fatalf("Click() error = %v", err)
	}

	if err := page.InsertText(ctx, "bob"); err != nil {
		t.Fatalf("InsertText() error = %v", err)
	}

	if got := cdpValueOf(t, ctx, page, "User"); got != "bob" {
		t.Errorf("User value = %q, want %q", got, "bob")
	}
}

func TestCDP_DispatchKey_TypesAPrintableKeyWithItsKeyEvents(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/keys"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}

	for _, action := range []string{"down", "up"} {
		if err := page.DispatchKey(ctx, KeyEvent{Action: action, Key: "7", Code: "Digit7", Text: "7"}); err != nil {
			t.Fatalf("DispatchKey(%s) error = %v", action, err)
		}
	}

	cdpAwaitTitle(t, ctx, page, "keydown 7")
	if got := cdpValueOf(t, ctx, page, "Code"); got != "7" {
		t.Errorf("Code value = %q, want %q", got, "7")
	}
}

func TestCDP_DispatchKey_SpaceTogglesTheFocusedCheckbox(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/keys#agree"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}

	for _, action := range []string{"down", "up"} {
		if err := page.DispatchKey(ctx, KeyEvent{Action: action, Key: " ", Code: "Space", Text: " "}); err != nil {
			t.Fatalf("DispatchKey(%s) error = %v", action, err)
		}
	}

	if got := cdpValueOf(t, ctx, page, "Agree"); got != "checked" {
		t.Errorf("Agree value = %q, want the checkbox checked", got)
	}
}

func TestCDP_DispatchKey_EnterSubmitsTheFocusedForm(t *testing.T) {
	page, ctx, elements := cdpFormPage(t)
	if err := page.Type(ctx, cdpElement(t, elements, "User").NodeID, "bob"); err != nil {
		t.Fatalf("Type() error = %v", err)
	}

	for _, action := range []string{"down", "up"} {
		if err := page.DispatchKey(ctx, KeyEvent{Action: action, Key: "Enter", Code: "Enter"}); err != nil {
			t.Fatalf("DispatchKey(%s) error = %v", action, err)
		}
	}

	cdpAwaitTitle(t, ctx, page, "submitted bob")
}

func TestCDP_NewPage_OpensNewWindowsInItsOwnTab(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	elements, _, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}

	if err := page.Click(ctx, cdpElement(t, elements, "Pop up").NodeID); err != nil {
		t.Fatalf("Click() error = %v", err)
	}

	cdpAwaitTitle(t, ctx, page, "Next")
	if url, _, _ := page.Location(ctx); url != site.URL+"/next" {
		t.Errorf("Location() url = %q, want %q", url, site.URL+"/next")
	}
}

func TestCDP_StartScreencast_AcknowledgesEveryFrame(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}

	frames := make(chan []byte, 16)
	stop, err := page.StartScreencast(ctx, func(jpeg []byte) {
		select {
		case frames <- jpeg:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartScreencast() error = %v", err)
	}
	defer stop()

	for i := range 4 {
		if i > 0 {
			for len(frames) > 0 {
				<-frames
			}
			target := []string{"/", "/next"}[i%2]
			if err := page.Navigate(ctx, site.URL+target); err != nil {
				t.Fatalf("Navigate() error = %v", err)
			}
		}
		select {
		case frame := <-frames:
			if !strings.HasPrefix(string(frame), "\xff\xd8") {
				t.Fatalf("frame %d is not a JPEG: % x", i, frame[:min(len(frame), 4)])
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no screencast frame %d within 10s; unacknowledged frames stop the stream", i)
		}
	}
}

// cdpDisconnectedPage returns a page on the test site whose driver has been closed under it.
func cdpDisconnectedPage(t *testing.T) (Page, context.Context, string) {
	t.Helper()
	site := newCDPTestSite(t)
	driver := newCDPTestDriver(t)
	page, ctx := newCDPTestPage(t, driver)
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	if err := driver.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return page, ctx, site.URL
}

func TestCDP_Navigate_ReportsLostPageAfterDisconnect(t *testing.T) {
	page, ctx, site := cdpDisconnectedPage(t)

	if err := page.Navigate(ctx, site+"/next"); !errors.Is(err, ErrPageLost) {
		t.Errorf("Navigate() after disconnect error = %v, want ErrPageLost", err)
	}
}

func TestCDP_Elements_ReportsLostPageAfterDisconnect(t *testing.T) {
	page, ctx, _ := cdpDisconnectedPage(t)

	if _, _, err := page.Elements(ctx); !errors.Is(err, ErrPageLost) {
		t.Errorf("Elements() after disconnect error = %v, want ErrPageLost", err)
	}
}

// cdpTrapCollected reports whether the element the trap page detached has been garbage collected.
func cdpTrapCollected(t *testing.T, ctx context.Context, page Page) bool {
	t.Helper()
	var collected bool
	err := page.(*cdpPage).do(ctx, func(ctx context.Context) error {
		for range 3 {
			if _, err := chromedp.Call(ctx, heapprofiler.CollectGarbage, cdp.Empty{}); err != nil {
				return err
			}
		}
		res, err := evaluate(ctx, `window.ref.deref() === undefined`, true)
		if err != nil {
			return err
		}
		return json.Unmarshal(res.Value, &collected)
	})
	if err != nil {
		t.Fatalf("checking the trapped element: %v", err)
	}
	return collected
}

// chromedp still sends a command on a done context half the time: one round would let a leak pass.
const cdpTrapRounds = 6

func cdpAssertTrapReleased(t *testing.T, ctx context.Context, page Page, site string, op func(ctx context.Context) error) {
	t.Helper()
	for round := range cdpTrapRounds {
		if err := page.Navigate(ctx, site+"/trap"); err != nil {
			t.Fatalf("Navigate() error = %v", err)
		}
		opCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		err := op(opCtx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("round %d: operation error = %v, want context.DeadlineExceeded", round, err)
		}
		if !cdpTrapCollected(t, ctx, page) {
			t.Fatalf("round %d: the element outlived the timed-out operation", round)
		}
	}
}

func TestCDP_Elements_ReleasesSnapshotObjectsAfterTimeout(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))

	cdpAssertTrapReleased(t, ctx, page, site.URL, func(ctx context.Context) error {
		_, _, err := page.Elements(ctx)
		return err
	})
}

func TestCDP_Select_ReleasesNodeAfterTimeout(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))

	cdpAssertTrapReleased(t, ctx, page, site.URL, func(ctx context.Context) error {
		var node cdp.BackendNodeID
		err := page.(*cdpPage).do(ctx, func(ctx context.Context) error {
			res, err := evaluate(ctx, `document.getElementById('s')`, false)
			if err != nil {
				return err
			}
			described, err := chromedp.Call(ctx, dom.DescribeNode, dom.DescribeNodeParams{ObjectID: res.ObjectID})
			if err != nil {
				return err
			}
			node = described.Node.BackendNodeID
			_, err = chromedp.Call(ctx, runtime.ReleaseObjectGroup, runtime.ReleaseObjectGroupParams{ObjectGroup: snapshotGroup})
			return err
		})
		if err != nil {
			t.Fatalf("finding the select: %v", err)
		}
		return page.Select(ctx, int64(node), "x")
	})
}
