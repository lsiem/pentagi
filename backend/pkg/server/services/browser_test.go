package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"pentagi/pkg/browser"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/jinzhu/gorm"
	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const browserTestFlowID = 42

var (
	browserViewPrivs  = []string{"flows.view"}
	browserEditPrivs  = []string{"flows.view", "flows.edit"}
	browserAdminPrivs = []string{"flows.admin"}
)

type browserFixture struct {
	db     *gorm.DB
	mgr    *browser.Manager
	driver *fakeBrowserDriver
	srv    *httptest.Server
}

func newBrowserFixture(t *testing.T, mgr *browser.Manager, driver *fakeBrowserDriver, origins []string) *browserFixture {
	t.Helper()
	db := setupFlowFileServiceTestDB(t)
	seedFlow(t, db, browserTestFlowID, 1)
	// Every connection to sqlite's :memory: opens an empty database of its own.
	db.DB().SetMaxOpenConns(1)
	require.NoError(t, db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, mail TEXT NOT NULL, name TEXT NOT NULL DEFAULT '')`).Error)
	require.NoError(t, db.Exec(`INSERT INTO users (id, mail, name) VALUES (1, 'alice@example.com', 'Alice'), (2, 'bob@example.com', '')`).Error)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		uid, _ := strconv.ParseUint(c.GetHeader("X-Test-Uid"), 10, 64)
		c.Set("uid", uid)
		c.Set("prm", strings.Split(c.GetHeader("X-Test-Prm"), ","))
	})
	svc := NewBrowserService(db, mgr, origins)
	engine.GET("/flows/:flowID/browser/ws", svc.ServeFlowBrowser)
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { mgr.Discard(browserTestFlowID) })
	return &browserFixture{db: db, mgr: mgr, driver: driver, srv: srv}
}

func newEnabledBrowserFixture(t *testing.T) *browserFixture {
	t.Helper()
	driver := &fakeBrowserDriver{}
	mgr := browser.NewManager(driver, 10, browser.WithDisconnectGrace(50*time.Millisecond))
	return newBrowserFixture(t, mgr, driver, []string{"*"})
}

func (f *browserFixture) acquire(t *testing.T) (*browser.Session, *fakeBrowserPage) {
	t.Helper()
	s, err := f.mgr.Acquire(context.Background(), browserTestFlowID)
	require.NoError(t, err)
	pages := f.driver.Pages()
	require.Len(t, pages, 1)
	return s, pages[0]
}

func (f *browserFixture) dial(t *testing.T, uid uint64, privs []string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	url := "ws" + strings.TrimPrefix(f.srv.URL, "http") + fmt.Sprintf("/flows/%d/browser/ws", browserTestFlowID)
	header := http.Header{}
	header.Set("X-Test-Uid", strconv.FormatUint(uid, 10))
	header.Set("X-Test-Prm", strings.Join(privs, ","))
	conn, resp, err := websocket.DefaultDialer.Dial(url, header)
	if err == nil {
		t.Cleanup(func() { conn.Close() })
	}
	return conn, resp, err
}

func (f *browserFixture) connect(t *testing.T, uid uint64, privs []string) *websocket.Conn {
	t.Helper()
	conn, _, err := f.dial(t, uid, privs)
	require.NoError(t, err)
	return conn
}

type browserMessage struct {
	Type         string `json:"type"`
	Active       bool   `json:"active"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	HumanControl bool   `json:"humanControl"`
	ControllerID *int64 `json:"controllerId"`
	Controller   string `json:"controller"`
	You          bool   `json:"you"`
	HelpReason   string `json:"helpReason"`
	Message      string `json:"message"`
}

func readBrowser(t *testing.T, conn *websocket.Conn) (int, []byte) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	kind, data, err := conn.ReadMessage()
	require.NoError(t, err, "no message from the browser socket within 2s")
	return kind, data
}

func readBrowserText(t *testing.T, conn *websocket.Conn, want func(browserMessage) bool) browserMessage {
	t.Helper()
	for {
		kind, data := readBrowser(t, conn)
		if kind != websocket.TextMessage {
			continue
		}
		var msg browserMessage
		require.NoError(t, json.Unmarshal(data, &msg))
		if want(msg) {
			return msg
		}
	}
}

func readBrowserError(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	return readBrowserText(t, conn, func(m browserMessage) bool { return m.Type == "error" }).Message
}

func readBrowserState(t *testing.T, conn *websocket.Conn, want func(browserMessage) bool) browserMessage {
	t.Helper()
	return readBrowserText(t, conn, func(m browserMessage) bool { return m.Type == "state" && want(m) })
}

func sendBrowser(t *testing.T, conn *websocket.Conn, msg string) {
	t.Helper()
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(msg)))
}

// takeControl waits for the socket to attach first: a take sent earlier is refused as inactive.
func takeControl(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	readBrowserState(t, conn, func(m browserMessage) bool { return m.Active })
	sendBrowser(t, conn, `{"type":"take"}`)
	readBrowserState(t, conn, func(m browserMessage) bool { return m.You })
}

func TestBrowser_ServeFlowBrowser_Returns404WhenDisabled(t *testing.T) {
	cases := []struct {
		name string
		mgr  *browser.Manager
	}{
		{"nil manager", nil},
		{"manager without a driver", browser.NewManager(nil, 10)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBrowserFixture(t, tc.mgr, nil, []string{"*"})

			_, resp, err := f.dial(t, 1, browserEditPrivs)

			require.ErrorIs(t, err, websocket.ErrBadHandshake)
			require.Equal(t, http.StatusNotFound, resp.StatusCode)
		})
	}
}

func TestBrowser_ServeFlowBrowser_Returns404ForUnknownFlow(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"hard deleted", "DELETE FROM flows"},
		{"soft deleted", "UPDATE flows SET deleted_at = CURRENT_TIMESTAMP"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newEnabledBrowserFixture(t)
			require.NoError(t, f.db.Exec(tc.query).Error)

			_, resp, err := f.dial(t, 1, browserAdminPrivs)

			require.ErrorIs(t, err, websocket.ErrBadHandshake)
			require.Equal(t, http.StatusNotFound, resp.StatusCode)
		})
	}
}

func TestBrowser_ServeFlowBrowser_Returns403ForForeignFlow(t *testing.T) {
	cases := []struct {
		name  string
		uid   uint64
		privs []string
	}{
		{"another user's flow", 2, browserEditPrivs},
		{"own flow without flows.view", 1, []string{"flows.edit"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newEnabledBrowserFixture(t)

			_, resp, err := f.dial(t, tc.uid, tc.privs)

			require.ErrorIs(t, err, websocket.ErrBadHandshake)
			require.Equal(t, http.StatusForbidden, resp.StatusCode)
		})
	}
}

func TestBrowser_ServeFlowBrowser_AcceptsOnlyItsOwnOrListedOrigins(t *testing.T) {
	for _, tc := range []struct {
		name    string
		origins []string
		origin  func(srvHost string) string
		status  int
	}{
		{"a foreign origin under the default allow-all", []string{"*"},
			func(string) string { return "https://evil.test" }, http.StatusForbidden},
		{"another port of the same host", []string{"*"},
			func(host string) string { return "http://" + strings.Split(host, ":")[0] + ":3000" }, http.StatusForbidden},
		{"the server's own origin", []string{"*"},
			func(host string) string { return "http://" + host }, http.StatusSwitchingProtocols},
		{"no origin, as a non-browser client sends", []string{"*"},
			func(string) string { return "" }, http.StatusSwitchingProtocols},
		{"an explicitly listed origin", []string{"https://ui.example"},
			func(string) string { return "https://ui.example" }, http.StatusSwitchingProtocols},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver := &fakeBrowserDriver{}
			f := newBrowserFixture(t, browser.NewManager(driver, 10), driver, tc.origins)
			url := "ws" + strings.TrimPrefix(f.srv.URL, "http") + fmt.Sprintf("/flows/%d/browser/ws", browserTestFlowID)
			header := http.Header{}
			header.Set("X-Test-Uid", "1")
			header.Set("X-Test-Prm", strings.Join(browserEditPrivs, ","))
			if origin := tc.origin(strings.TrimPrefix(f.srv.URL, "http://")); origin != "" {
				header.Set("Origin", origin)
			}

			conn, resp, err := websocket.DefaultDialer.Dial(url, header)
			if conn != nil {
				t.Cleanup(func() { conn.Close() })
			}

			require.NotNil(t, resp, "dial error = %v", err)
			assert.Equal(t, tc.status, resp.StatusCode)
		})
	}
}

func TestBrowser_ServeFlowBrowser_SendsStateOnConnect(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)

	kind, data := readBrowser(t, conn)

	require.Equal(t, websocket.TextMessage, kind)
	var msg map[string]any
	require.NoError(t, json.Unmarshal(data, &msg))
	require.Equal(t, "state", msg["type"])
	require.Equal(t, true, msg["active"])
	require.Equal(t, false, msg["you"])
	require.Equal(t, false, msg["humanControl"])
	require.Contains(t, msg, "controllerId")
	require.Nil(t, msg["controllerId"])
}

func TestBrowser_ServeFlowBrowser_AttachesWhenSessionAppears(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	conn := f.connect(t, 1, browserEditPrivs)
	first := readBrowserState(t, conn, func(browserMessage) bool { return true })
	require.False(t, first.Active)

	f.acquire(t)

	readBrowserState(t, conn, func(m browserMessage) bool { return m.Active })
}

func TestBrowser_ServeFlowBrowser_RelaysFramesAsBinary(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	_, page := f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)
	readBrowserState(t, conn, func(m browserMessage) bool { return m.Active })

	page.pushFrame([]byte{0xFF, 0xD8, 0x01})

	kind, data := readBrowser(t, conn)
	require.Equal(t, websocket.BinaryMessage, kind)
	require.Equal(t, []byte{0xFF, 0xD8, 0x01}, data)
}

func TestBrowser_ServeFlowBrowser_TakeNeedsEditPrivilege(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	s, _ := f.acquire(t)
	conn := f.connect(t, 1, browserViewPrivs)
	readBrowserState(t, conn, func(m browserMessage) bool { return m.Active })

	sendBrowser(t, conn, `{"type":"take"}`)

	require.Contains(t, readBrowserError(t, conn), "not permitted")
	require.False(t, s.State().HumanControl)
}

func TestBrowser_ServeFlowBrowser_AdminTakesFromAnotherUser(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	s, _ := f.acquire(t)
	owner := f.connect(t, 1, browserEditPrivs)
	takeControl(t, owner)
	admin := f.connect(t, 2, browserAdminPrivs)

	takeControl(t, admin)

	require.Equal(t, int64(2), s.State().ControllerID)
}

func TestBrowser_ServeFlowBrowser_NamesTheController(t *testing.T) {
	for _, tt := range []struct {
		name       string
		controller uint64
		privs      []string
		want       string
	}{
		{"by name", 1, browserEditPrivs, "Alice"},
		{"by mail when the name is empty", 2, browserAdminPrivs, "bob@example.com"},
		{"by number when the user is gone", 7, browserAdminPrivs, "user 7"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newEnabledBrowserFixture(t)
			f.acquire(t)
			viewer := f.connect(t, 3, browserAdminPrivs)
			readBrowserState(t, viewer, func(m browserMessage) bool { return m.Active })

			takeControl(t, f.connect(t, tt.controller, tt.privs))

			got := readBrowserState(t, viewer, func(m browserMessage) bool { return m.HumanControl })
			require.Equal(t, tt.want, got.Controller)
		})
	}
}

func TestBrowser_ServeFlowBrowser_ForwardsInputOnlyFromController(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	s, page := f.acquire(t)
	controller := f.connect(t, 1, browserEditPrivs)
	takeControl(t, controller)
	viewer := f.connect(t, 2, browserAdminPrivs)
	readBrowserState(t, viewer, func(m browserMessage) bool { return m.HumanControl })

	sendBrowser(t, viewer, `{"type":"mouse","action":"down","x":10,"y":20,"button":"left"}`)
	require.Contains(t, readBrowserError(t, viewer), "not permitted")
	sendBrowser(t, viewer, `{"type":"release","note":"mine now"}`)
	require.Contains(t, readBrowserError(t, viewer), "not permitted")

	require.False(t, page.Called("DispatchMouse"), "page calls = %v", page.Calls())
	st := s.State()
	require.True(t, st.HumanControl)
	require.Equal(t, int64(1), st.ControllerID)

	sendBrowser(t, controller, `{"type":"mouse","action":"down","x":10,"y":20,"button":"left"}`)
	sendBrowser(t, controller, `{"type":"navigate","url":"chrome://settings"}`)
	readBrowserError(t, controller)
	require.True(t, page.Called("DispatchMouse down"), "page calls = %v", page.Calls())
}

func TestBrowser_ServeFlowBrowser_NavigateRefusesNonWebSchemes(t *testing.T) {
	for _, url := range []string{"file:///etc/passwd", "chrome://settings", "javascript:alert(1)"} {
		t.Run(url, func(t *testing.T) {
			f := newEnabledBrowserFixture(t)
			_, page := f.acquire(t)
			conn := f.connect(t, 1, browserEditPrivs)
			takeControl(t, conn)

			sendBrowser(t, conn, fmt.Sprintf(`{"type":"navigate","url":%q}`, url))

			require.NotEmpty(t, readBrowserError(t, conn))
			require.False(t, page.Called("Navigate"), "page calls = %v", page.Calls())
		})
	}
}

func TestBrowser_ServeFlowBrowser_RefusesMalformedInput(t *testing.T) {
	for _, msg := range []string{
		`{"type":"mouse","action":"click","x":1,"y":2,"button":"left"}`,
		`{"type":"mouse","action":"","x":1,"y":2,"button":"left"}`,
		`{"type":"mouse","action":"down","x":1,"y":2,"button":"back"}`,
		`{"type":"mouse","action":"down","x":1,"y":2}`,
		`{"type":"mouse","action":"move","x":1,"y":2,"button":"forward"}`,
		`{"type":"key","action":"press","key":"a","code":"KeyA","modifiers":0}`,
		`{"type":"key","action":"","key":"a","code":"KeyA","modifiers":0}`,
		`{"type":"key","action":"down","key":"a","code":"KeyA","text":"more than one character"}`,
	} {
		t.Run(msg, func(t *testing.T) {
			f := newEnabledBrowserFixture(t)
			_, page := f.acquire(t)
			conn := f.connect(t, 1, browserEditPrivs)
			takeControl(t, conn)

			sendBrowser(t, conn, msg)

			require.Equal(t, "malformed message", readBrowserError(t, conn))
			require.Equal(t, []string{"StartScreencast"}, page.Calls())
		})
	}
}

func TestBrowser_ServeFlowBrowser_ForwardsEachInputKind(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	_, page := f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)
	takeControl(t, conn)

	for _, msg := range []string{
		`{"type":"mouse","action":"move","x":1,"y":2}`,
		`{"type":"wheel","x":1,"y":2,"deltaX":0,"deltaY":120}`,
		`{"type":"key","action":"down","key":"Enter","code":"Enter","modifiers":0}`,
		`{"type":"key","action":"up","key":"Enter","code":"Enter","modifiers":0}`,
		`{"type":"key","action":"down","key":"ü","code":"BracketLeft","modifiers":0,"text":"ü"}`,
		`{"type":"text","text":"abc"}`,
		`{"type":"navigate","url":"https://target.test/login"}`,
		`{"type":"back"}`,
		`{"type":"reload"}`,
		`{"type":"bogus"}`,
	} {
		sendBrowser(t, conn, msg)
	}
	require.Contains(t, readBrowserError(t, conn), "unknown message type")

	require.Equal(t, []string{
		"StartScreencast",
		"DispatchMouse move",
		"DispatchWheel",
		"DispatchKey down", "Location",
		"DispatchKey up",
		"DispatchKey down ü", "Location",
		"InsertText", "Location",
		"Navigate https://target.test/login", "Location",
		"Back", "Location",
		"Reload", "Location",
	}, page.Calls())
}

func TestBrowser_ServeFlowBrowser_FollowsSessionAcrossDiscard(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)
	readBrowserState(t, conn, func(m browserMessage) bool { return m.Active })

	f.mgr.Discard(browserTestFlowID)
	readBrowserState(t, conn, func(m browserMessage) bool { return !m.Active })
	_, err := f.mgr.Acquire(context.Background(), browserTestFlowID)
	require.NoError(t, err)

	readBrowserState(t, conn, func(m browserMessage) bool { return m.Active })
}

func TestBrowser_ServeFlowBrowser_ReleaseCarriesNote(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	s, _ := f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)
	takeControl(t, conn)
	notes := make(chan string, 1)
	go func() {
		note, _ := s.RequestHelp(context.Background(), "flow", "log in")
		notes <- note
	}()
	readBrowserState(t, conn, func(m browserMessage) bool { return m.HelpReason == "log in" })

	sendBrowser(t, conn, `{"type":"release","note":"logged in"}`)

	select {
	case note := <-notes:
		require.Equal(t, "logged in", note)
	case <-time.After(2 * time.Second):
		t.Fatal("RequestHelp did not return within 2s of the release")
	}
}

func TestBrowser_ServeFlowBrowser_DisconnectStartsGrace(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	s, _ := f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)
	takeControl(t, conn)

	require.NoError(t, conn.Close())
	closed := time.Now()

	deadline := time.After(2 * time.Second)
	for s.State().HumanControl {
		select {
		case <-deadline:
			t.Fatal("control did not return to the agent within 2s of the disconnect")
		case <-time.After(5 * time.Millisecond):
		}
	}
	require.GreaterOrEqual(t, time.Since(closed), 50*time.Millisecond)
}

func TestBrowser_ServeFlowBrowser_KeepsControlWhileTheUserHasAnotherSocket(t *testing.T) {
	f := newEnabledBrowserFixture(t)
	s, _ := f.acquire(t)
	driving := f.connect(t, 1, browserEditPrivs)
	takeControl(t, driving)
	watching := f.connect(t, 1, browserEditPrivs)
	readBrowserState(t, watching, func(m browserMessage) bool { return m.You })

	require.NoError(t, watching.Close())
	time.Sleep(300 * time.Millisecond)
	require.True(t, s.State().HumanControl, "control returned while another socket of the user was open")

	require.NoError(t, driving.Close())
	deadline := time.After(2 * time.Second)
	for s.State().HumanControl {
		select {
		case <-deadline:
			t.Fatal("control did not return to the agent within 2s of the last socket closing")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestBrowser_ServeFlowBrowser_NeverLogsInput(t *testing.T) {
	hook := new(test.Hook)
	hooks := logrus.StandardLogger().ReplaceHooks(logrus.LevelHooks{})
	logrus.AddHook(hook)
	level := logrus.GetLevel()
	logrus.SetLevel(logrus.TraceLevel)
	t.Cleanup(func() {
		logrus.SetLevel(level)
		logrus.StandardLogger().ReplaceHooks(hooks)
	})
	f := newEnabledBrowserFixture(t)
	f.acquire(t)
	conn := f.connect(t, 1, browserEditPrivs)
	takeControl(t, conn)

	sendBrowser(t, conn, `{"type":"text","text":"hunter2"}`)
	sendBrowser(t, conn, `{"type":"key","action":"down","key":"hunter2","code":"KeyH","modifiers":0}`)
	sendBrowser(t, conn, `{"type":"navigate","url":"https://hunter2.test/"}`)
	sendBrowser(t, conn, `{"type":"text","text":"hunter2"`)
	readBrowserError(t, conn)

	for _, entry := range hook.AllEntries() {
		require.NotContains(t, entry.Message, "hunter2")
		for key, value := range entry.Data {
			require.NotContains(t, fmt.Sprint(value), "hunter2", "field %s", key)
		}
	}
}
