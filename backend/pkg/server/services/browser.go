package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"pentagi/pkg/browser"
	"pentagi/pkg/server/models"
	"pentagi/pkg/server/response"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/jinzhu/gorm"
)

const (
	browserPollInterval   = 500 * time.Millisecond
	browserPingInterval   = 20 * time.Second
	browserPongWait       = 45 * time.Second
	browserWriteTimeout   = 10 * time.Second
	browserActionTimeout  = 15 * time.Second
	browserMaxMessageSize = 64 << 10
	browserErrorBacklog   = 16
	browserMaxKeyRunes    = 2 // a key types one character, which may take two runes, such as an emoji with a modifier
)

var (
	errBrowserTakeNotPermitted = errors.New("not permitted: taking control of the browser needs the flows.edit privilege")
	errBrowserNotController    = errors.New("not permitted: take control of the browser first")
	errBrowserInactive         = errors.New("the browser session is not active")
	errBrowserMalformed        = errors.New("malformed message")
	errBrowserUnknownMessage   = errors.New("unknown message type")
)

type BrowserService struct {
	db       *gorm.DB
	browsers *browser.Manager
	upgrader websocket.Upgrader

	mu    sync.Mutex
	conns map[browserConnKey]int
}

type browserConnKey struct {
	flowID int64
	userID int64
}

// NewBrowserService accepts an upgrade with no Origin, from its own origin or from one listed in
// origins: a page on another origin must not watch or drive the browser with the user's cookie,
// and SameSite does not stop one on another port or a sibling subdomain. The frontend connects
// from its own origin, so the "*" of the default CORS_ORIGINS does not open this endpoint.
func NewBrowserService(db *gorm.DB, browsers *browser.Manager, origins []string) *BrowserService {
	ov := newOriginValidator(slices.DeleteFunc(slices.Clone(origins), func(o string) bool { return o == "*" }))
	return &BrowserService{
		db:       db,
		browsers: browsers,
		conns:    make(map[browserConnKey]int),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool {
				return ov.validateOrigin(r.Header.Get("Origin"), r.Host)
			},
		},
	}
}

type browserClientMessage struct {
	Type      string  `json:"type"`
	Note      string  `json:"note"`
	Action    string  `json:"action"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Button    string  `json:"button"`
	DeltaX    float64 `json:"deltaX"`
	DeltaY    float64 `json:"deltaY"`
	Key       string  `json:"key"`
	Code      string  `json:"code"`
	Modifiers int     `json:"modifiers"`
	Text      string  `json:"text"`
	URL       string  `json:"url"`
}

type browserStateMessage struct {
	Type         string `json:"type"`
	Active       bool   `json:"active"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	HumanControl bool   `json:"humanControl"`
	ControllerID *int64 `json:"controllerId"`
	Controller   string `json:"controller,omitempty"`
	You          bool   `json:"you"`
	HelpReason   string `json:"helpReason"`
}

type browserErrorMessage struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// ServeFlowBrowser streams the flow's browser as JPEG frames and state messages, and takes
// the controlling user's input
// @Summary Live view and control of the flow's browser over WebSocket
// @Tags Flows
// @Security BearerAuth
// @Param flowID path int true "flow id" minimum(0)
// @Success 101 "switching protocols to websocket"
// @Failure 403 {object} response.errorResp "viewing the flow's browser not permitted"
// @Failure 404 {object} response.errorResp "flow not found or browser not enabled"
// @Router /flows/{flowID}/browser/ws [get]
func (s *BrowserService) ServeFlowBrowser(c *gin.Context) {
	if !s.browsers.Enabled() {
		response.Error(c, response.ErrFlowsBrowserNotEnabled, nil)
		return
	}

	flowID, err := strconv.ParseUint(c.Param("flowID"), 10, 64)
	if err != nil {
		response.Error(c, response.ErrFlowsInvalidRequest, err)
		return
	}

	uid := c.GetUint64("uid")
	privs := c.GetStringSlice("prm")
	admin := slices.Contains(privs, "flows.admin")

	var flow models.Flow
	if err := s.db.Select("id, user_id").Where("id = ?", flowID).Take(&flow).Error; err != nil {
		if gorm.IsRecordNotFoundError(err) {
			response.Error(c, response.ErrFlowsNotFound, err)
		} else {
			response.Error(c, response.ErrInternal, err)
		}
		return
	}
	if !admin && (flow.UserID != uid || !slices.Contains(privs, "flows.view")) {
		response.Error(c, response.ErrNotPermitted, nil)
		return
	}

	conn, err := s.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}

	key := browserConnKey{flowID: int64(flowID), userID: int64(uid)}
	s.openConn(key)
	v := &browserViewer{
		conn:     conn,
		browsers: s.browsers,
		flowID:   int64(flowID),
		userID:   int64(uid),
		admin:    admin,
		canTake:  admin || slices.Contains(privs, "flows.edit"),
		errs:     make(chan string, browserErrorBacklog),
		nameOf:   s.userName,
	}
	v.run(c.Request.Context())

	s.closeConn(key)
}

// userName is what a viewer is shown for the user in control: the name, else the mail, else the number.
func (s *BrowserService) userName(userID int64) string {
	var name, mail string
	err := s.db.Table("users").Select("name, mail").Where("id = ?", userID).Row().Scan(&name, &mail)
	switch {
	case err == nil && name != "":
		return name
	case err == nil && mail != "":
		return mail
	default:
		return "user " + strconv.FormatInt(userID, 10)
	}
}

func (s *BrowserService) openConn(key browserConnKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns[key]++
}

// closeConn starts the grace period only when the user's last socket on the flow ends: closing
// a watch-only tab must not hand control back while another tab is still driving. Disconnected
// runs under the lock so a socket opening concurrently attaches, and calls Reconnected, after it.
// The flow's current session is asked, not the socket's: the last socket may never have attached.
func (s *BrowserService) closeConn(key browserConnKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns[key]--
	if s.conns[key] > 0 {
		return
	}
	delete(s.conns, key)
	if session, ok := s.browsers.Get(key.flowID); ok {
		session.Disconnected(key.userID)
	}
}

// browserViewer is one socket. The writer goroutine owns every write to it; the reader turns
// client messages into session calls. Nothing a client sends may be logged.
type browserViewer struct {
	conn     *websocket.Conn
	browsers *browser.Manager
	flowID   int64
	userID   int64
	admin    bool
	canTake  bool
	session  atomic.Pointer[browser.Session]
	errs     chan string
	nameOf   func(userID int64) string
	// named and name cache the last controller looked up; only the writer goroutine touches them.
	named int64
	name  string
}

func (v *browserViewer) run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	written := make(chan struct{})
	go func() {
		defer close(written)
		defer v.conn.Close()
		v.write(ctx)
	}()

	v.read(ctx)
	cancel()
	<-written
}

// write follows the flow's session, polling while there is none, since a session appears
// only when the agent first opens a page.
func (v *browserViewer) write(ctx context.Context) {
	ping := time.NewTicker(browserPingInterval)
	defer ping.Stop()
	poll := time.NewTicker(browserPollInterval)
	defer poll.Stop()

	var closed *browser.Session
	announced := false
	for {
		if s, ok := v.browsers.Get(v.flowID); ok && s != closed {
			if !v.watch(ctx, s, ping) {
				return
			}
			closed, announced = s, true
			continue
		}
		if !announced {
			if !v.sendState(browser.State{}) {
				return
			}
			announced = true
		}
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		case <-ping.C:
			if !v.ping() {
				return
			}
		case msg := <-v.errs:
			if !v.sendError(msg) {
				return
			}
		}
	}
}

// watch relays s until it closes, reporting true, or until the socket ends, reporting false.
func (v *browserViewer) watch(ctx context.Context, s *browser.Session, ping *time.Ticker) bool {
	frames, states, cancel := s.Subscribe()
	defer cancel()
	v.session.Store(s)
	s.Reconnected(v.userID)

	onState := func(st browser.State) (attached, ok bool) {
		if !v.sendState(st) {
			return false, false
		}
		if !st.Active {
			v.session.CompareAndSwap(s, nil)
			return false, true
		}
		return true, true
	}

	if attached, ok := onState(<-states); !attached {
		return ok
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case frame := <-frames:
			if !v.writeMessage(websocket.BinaryMessage, frame) {
				return false
			}
		case st := <-states:
			if attached, ok := onState(st); !attached {
				return ok
			}
		case msg := <-v.errs:
			if !v.sendError(msg) {
				return false
			}
		case <-ping.C:
			if !v.ping() {
				return false
			}
		}
	}
}

func (v *browserViewer) read(ctx context.Context) {
	v.conn.SetReadLimit(browserMaxMessageSize)
	extend := func(string) error { return v.conn.SetReadDeadline(time.Now().Add(browserPongWait)) }
	_ = extend("")
	v.conn.SetPongHandler(extend)

	for {
		kind, data, err := v.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = extend("")

		var msg browserClientMessage
		if kind != websocket.TextMessage || json.Unmarshal(data, &msg) != nil {
			v.reportError(errBrowserMalformed)
			continue
		}
		if err := v.handle(ctx, msg); err != nil {
			v.reportError(err)
		}
	}
}

func (v *browserViewer) handle(ctx context.Context, msg browserClientMessage) error {
	s := v.session.Load()
	if s == nil {
		return errBrowserInactive
	}
	ctx, cancel := context.WithTimeout(ctx, browserActionTimeout)
	defer cancel()

	// Pointer moves, wheel scrolls and key releases cannot navigate, so they skip the location
	// refresh that every other input pays for.
	switch msg.Type {
	case "take":
		if !v.canTake {
			return errBrowserTakeNotPermitted
		}
		return s.Take(v.userID, v.admin)
	case "release":
		return s.Release(v.userID, msg.Note)
	case "mouse":
		if !validMouse(msg.Action, msg.Button) {
			return errBrowserMalformed
		}
		ev := browser.MouseEvent{Action: msg.Action, Button: msg.Button, X: msg.X, Y: msg.Y}
		run := s.Human
		if msg.Action == "move" {
			run = s.HumanMotion
		}
		return run(ctx, v.userID, func(p browser.Page) error { return p.DispatchMouse(ctx, ev) })
	case "wheel":
		ev := browser.WheelEvent{X: msg.X, Y: msg.Y, DeltaX: msg.DeltaX, DeltaY: msg.DeltaY}
		return s.HumanMotion(ctx, v.userID, func(p browser.Page) error { return p.DispatchWheel(ctx, ev) })
	case "key":
		if msg.Action != "down" && msg.Action != "up" || utf8.RuneCountInString(msg.Text) > browserMaxKeyRunes {
			return errBrowserMalformed
		}
		ev := browser.KeyEvent{Action: msg.Action, Key: msg.Key, Code: msg.Code, Modifiers: msg.Modifiers, Text: msg.Text}
		run := s.Human
		if msg.Action == "up" {
			run = s.HumanMotion
		}
		return run(ctx, v.userID, func(p browser.Page) error { return p.DispatchKey(ctx, ev) })
	case "text":
		return s.Human(ctx, v.userID, func(p browser.Page) error { return p.InsertText(ctx, msg.Text) })
	case "navigate":
		if err := browser.ValidateURL(msg.URL); err != nil {
			return err
		}
		return s.Human(ctx, v.userID, func(p browser.Page) error { return p.Navigate(ctx, msg.URL) })
	case "back":
		return s.Human(ctx, v.userID, func(p browser.Page) error { return p.Back(ctx) })
	case "reload":
		return s.Human(ctx, v.userID, func(p browser.Page) error { return p.Reload(ctx) })
	default:
		return errBrowserUnknownMessage
	}
}

// validMouse lets a move carry no button, since the pointer moves with none pressed.
func validMouse(action, button string) bool {
	switch action {
	case "move":
		return button == "" || validMouseButton(button)
	case "down", "up":
		return validMouseButton(button)
	default:
		return false
	}
}

func validMouseButton(button string) bool {
	return button == "left" || button == "middle" || button == "right"
}

// reportError drops the message when the writer is that far behind, so the reader never waits
// on a slow socket.
func (v *browserViewer) reportError(err error) {
	if errors.Is(err, browser.ErrNotController) {
		err = errBrowserNotController
	}
	select {
	case v.errs <- err.Error():
	default:
	}
}

func (v *browserViewer) sendState(st browser.State) bool {
	msg := browserStateMessage{
		Type:         "state",
		Active:       st.Active,
		URL:          st.URL,
		Title:        st.Title,
		HumanControl: st.HumanControl,
		You:          st.HumanControl && st.ControllerID == v.userID,
		HelpReason:   st.HelpReason,
	}
	if st.HumanControl {
		msg.ControllerID = &st.ControllerID
		if v.named != st.ControllerID {
			v.named, v.name = st.ControllerID, v.nameOf(st.ControllerID)
		}
		msg.Controller = v.name
	}
	return v.sendJSON(msg)
}

func (v *browserViewer) sendError(message string) bool {
	return v.sendJSON(browserErrorMessage{Type: "error", Message: message})
}

func (v *browserViewer) sendJSON(msg any) bool {
	data, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	return v.writeMessage(websocket.TextMessage, data)
}

func (v *browserViewer) writeMessage(kind int, data []byte) bool {
	if err := v.conn.SetWriteDeadline(time.Now().Add(browserWriteTimeout)); err != nil {
		return false
	}
	return v.conn.WriteMessage(kind, data) == nil
}

func (v *browserViewer) ping() bool {
	return v.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(browserWriteTimeout)) == nil
}
