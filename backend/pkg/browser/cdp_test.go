package browser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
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
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newCDPTestDriver(t *testing.T) Driver {
	t.Helper()
	wsURL := os.Getenv("BROWSER_TEST_URL")
	if wsURL == "" {
		t.Skip("BROWSER_TEST_URL not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	driver, err := NewCDPDriver(ctx, wsURL)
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

func TestCDP_Page_ActsOnElementsByNodeID(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	elements, _, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}

	if err := page.Click(ctx, cdpElement(t, elements, "Sign in").NodeID); err != nil {
		t.Fatalf("Click() error = %v", err)
	}
	cdpAwaitTitle(t, ctx, page, "clicked")

	if err := page.Select(ctx, cdpElement(t, elements, "Role").NodeID, "Writer"); err != nil {
		t.Fatalf("Select() error = %v", err)
	}
	cdpAwaitTitle(t, ctx, page, "role w")

	if err := page.Type(ctx, cdpElement(t, elements, "User").NodeID, "alice"); err != nil {
		t.Fatalf("Type() error = %v", err)
	}
	if err := page.Press(ctx, "Enter"); err != nil {
		t.Fatalf("Press() error = %v", err)
	}
	cdpAwaitTitle(t, ctx, page, "submitted alice")

	png, err := page.Screenshot(ctx)
	if err != nil {
		t.Fatalf("Screenshot() error = %v", err)
	}
	if !strings.HasPrefix(string(png), "\x89PNG") {
		t.Errorf("Screenshot() is not a PNG: % x", png[:min(len(png), 8)])
	}
}

func TestCDP_Page_ForwardsHumanInput(t *testing.T) {
	site := newCDPTestSite(t)
	page, ctx := newCDPTestPage(t, newCDPTestDriver(t))
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	elements, _, err := page.Elements(ctx)
	if err != nil {
		t.Fatalf("Elements() error = %v", err)
	}
	if err := page.Click(ctx, cdpElement(t, elements, "User").NodeID); err != nil {
		t.Fatalf("Click() error = %v", err)
	}

	if err := page.InsertText(ctx, "bob"); err != nil {
		t.Fatalf("InsertText() error = %v", err)
	}
	for _, action := range []string{"down", "up"} {
		if err := page.DispatchKey(ctx, KeyEvent{Action: action, Key: "Enter", Code: "Enter"}); err != nil {
			t.Fatalf("DispatchKey(%s) error = %v", action, err)
		}
	}

	cdpAwaitTitle(t, ctx, page, "submitted bob")
}

func TestCDP_Page_OpensNewWindowInPlace(t *testing.T) {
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

func TestCDP_Page_StreamsScreencastFrames(t *testing.T) {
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

func TestCDP_Page_ReportsLostPageAfterDisconnect(t *testing.T) {
	site := newCDPTestSite(t)
	driver := newCDPTestDriver(t)
	page, ctx := newCDPTestPage(t, driver)
	if err := page.Navigate(ctx, site.URL+"/"); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}

	if err := driver.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if err := page.Navigate(ctx, site.URL+"/next"); !errors.Is(err, ErrPageLost) {
		t.Errorf("Navigate() after disconnect error = %v, want ErrPageLost", err)
	}
	if _, _, err := page.Elements(ctx); !errors.Is(err, ErrPageLost) {
		t.Errorf("Elements() after disconnect error = %v, want ErrPageLost", err)
	}
}
