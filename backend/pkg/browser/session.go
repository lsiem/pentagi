package browser

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

const locationRefreshTimeout = 5 * time.Second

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

type MouseEvent struct {
	Action, Button string // Action: move|down|up
	X, Y           float64
}

type WheelEvent struct{ X, Y, DeltaX, DeltaY float64 }

type KeyEvent struct {
	Action, Key, Code string // Action: down|up
	Modifiers         int
	Text              string // the character a down types; "" for a key that types none
}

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
	// Navigations counts the documents the main frame has committed, whoever navigated it.
	Navigations() uint64
	Close() error
}

// Intervention is the result of an agent action: whether a human drove the page since the agent's
// previous action, and their note.
type Intervention struct {
	Occurred bool
	Note     string
}

type helpRequest struct {
	owner  string
	reason string
	note   chan string
}

type subscriber struct {
	frames chan []byte
	states chan State
}

// Session is one flow's page and who drives it: the agent by default, or the one human holding
// control. Agent actions wait while a human holds control; page operations never overlap.
type Session struct {
	page           Page
	grace          time.Duration
	refreshTimeout time.Duration
	onChange       func()

	ops  chan struct{}
	done chan struct{}

	mu         sync.Mutex
	closed     bool
	controller int64
	agentTurn  chan struct{} // closed while the agent holds control
	help       *helpRequest
	intervened bool
	note       string
	graceTimer *time.Timer
	graceGen   uint64
	url, title string
	marks      uint64

	pubMu sync.Mutex

	castMu     sync.Mutex
	subs       atomic.Pointer[[]*subscriber]
	frameMu    sync.Mutex // serialises the frame sends, so each frames channel has one sender
	lastFrame  []byte     // Chromium sends a frame only when the page repaints
	stopCast   func()
	castCtx    context.Context
	castCancel context.CancelFunc
}

func newSession(page Page, grace time.Duration, onChange func()) *Session {
	agentTurn := make(chan struct{})
	close(agentTurn)
	castCtx, castCancel := context.WithCancel(context.Background())
	return &Session{
		page:           page,
		grace:          grace,
		refreshTimeout: locationRefreshTimeout,
		onChange:       onChange,
		ops:            make(chan struct{}, 1),
		done:           make(chan struct{}),
		agentTurn:      agentTurn,
		castCtx:        castCtx,
		castCancel:     castCancel,
	}
}

// Do runs fn against the page once the agent holds control, blocking while a human holds it.
func (s *Session) Do(ctx context.Context, fn func(Page) error) (Intervention, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return Intervention{}, ErrSessionClosed
		}
		turn := s.agentTurn
		s.mu.Unlock()

		select {
		case <-turn:
		case <-ctx.Done():
			return Intervention{}, ctx.Err()
		case <-s.done:
			return Intervention{}, ErrSessionClosed
		}
		if err := s.acquire(ctx); err != nil {
			return Intervention{}, err
		}

		s.mu.Lock()
		if s.controller != 0 {
			s.mu.Unlock()
			<-s.ops
			continue
		}
		intervention := Intervention{Occurred: s.intervened, Note: s.note}
		s.intervened, s.note = false, ""
		s.mu.Unlock()

		err := fn(s.page)
		s.refreshLocation(ctx)
		<-s.ops
		return intervention, err
	}
}

// Take gives control to userID. Only an admin may take it from another user.
func (s *Session) Take(userID int64, admin bool) error {
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return ErrSessionClosed
	case s.controller == userID:
		s.stopGraceLocked()
		s.mu.Unlock()
		return nil
	case s.controller != 0 && !admin:
		s.mu.Unlock()
		return ErrControlHeld
	}
	if s.controller == 0 {
		s.agentTurn = make(chan struct{})
	}
	s.stopGraceLocked()
	s.controller = userID
	s.intervened = true
	s.marks++
	s.mu.Unlock()
	s.publish(true)
	return nil
}

// Release hands control back to the agent. The note resolves a pending help request, or else is
// reported with the agent's next action.
func (s *Session) Release(userID int64, note string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	if userID == 0 || s.controller != userID {
		s.mu.Unlock()
		return ErrNotController
	}
	s.returnToAgentLocked()
	if s.help != nil {
		s.resolveHelpLocked(note)
		s.intervened, s.note = false, ""
	} else {
		s.note = note
	}
	s.mu.Unlock()
	s.publish(true)
	return nil
}

// Disconnected starts the grace period after which control returns to the agent.
func (s *Session) Disconnected(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || userID == 0 || s.controller != userID {
		return
	}
	s.stopGraceLocked()
	gen := s.graceGen
	s.graceTimer = time.AfterFunc(s.grace, func() { s.graceExpired(userID, gen) })
}

func (s *Session) Reconnected(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if userID != 0 && s.controller == userID {
		s.stopGraceLocked()
	}
}

func (s *Session) graceExpired(userID int64, gen uint64) {
	s.mu.Lock()
	if s.closed || gen != s.graceGen || s.controller != userID {
		s.mu.Unlock()
		return
	}
	s.returnToAgentLocked()
	s.mu.Unlock()
	s.publish(true)
}

// Human runs fn against the page for the user holding control, then refreshes the cached
// location. fn carries raw input: nothing about it may be logged.
func (s *Session) Human(ctx context.Context, userID int64, fn func(Page) error) error {
	return s.human(ctx, userID, fn, true)
}

// HumanMotion is Human for input that cannot navigate, such as pointer moves and wheel
// scrolls: it skips the location refresh, a browser round trip per event.
func (s *Session) HumanMotion(ctx context.Context, userID int64, fn func(Page) error) error {
	return s.human(ctx, userID, fn, false)
}

func (s *Session) human(ctx context.Context, userID int64, fn func(Page) error, refresh bool) error {
	if err := s.checkController(userID); err != nil {
		return err
	}
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-s.ops }()
	if err := s.checkController(userID); err != nil {
		return err
	}
	err := fn(s.page)
	if refresh {
		s.Touch()
		s.refreshLocation(ctx)
	}
	return err
}

// Epoch identifies the page as an action leaves it: it changes when a human takes control or sends
// input that can navigate, when an agent action is touched, and when the main frame commits a new
// document. Backend node ids restart in a new renderer, so an element reference read under one
// epoch may name a different element under the next.
func (s *Session) Epoch() uint64 {
	s.mu.Lock()
	marks := s.marks
	s.mu.Unlock()
	return marks + s.page.Navigations()
}

// Touch records an agent action on the page, so references read before it are refused.
func (s *Session) Touch() {
	s.mu.Lock()
	s.marks++
	s.mu.Unlock()
}

// RequestHelp blocks until a human resolves the request, by Release or by ResolveHelp with the
// same owner, and returns their note. owner names whose input channel answers it, the flow or one
// of its assistants. Control changes, including the controller's grace expiring, leave it pending.
func (s *Session) RequestHelp(ctx context.Context, owner, reason string) (string, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", ErrSessionClosed
	}
	if s.help != nil {
		s.mu.Unlock()
		return "", ErrHelpPending
	}
	req := &helpRequest{owner: owner, reason: reason, note: make(chan string, 1)}
	s.help = req
	s.mu.Unlock()
	s.publish(true)

	select {
	case note := <-req.note:
		return note, nil
	case <-s.done:
		return "", ErrSessionClosed
	case <-ctx.Done():
		s.mu.Lock()
		withdrawn := s.help == req
		if withdrawn {
			s.help = nil
		}
		s.mu.Unlock()
		if withdrawn {
			s.publish(true)
		}
		return "", ctx.Err()
	}
}

// ResolveHelp answers the pending help request of owner without touching control.
func (s *Session) ResolveHelp(owner, note string) bool {
	s.mu.Lock()
	if s.help == nil || s.help.owner != owner {
		s.mu.Unlock()
		return false
	}
	s.resolveHelpLocked(note)
	s.mu.Unlock()
	s.publish(true)
	return true
}

// State reads cached values only, so it never waits on the browser.
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return State{}
	}
	st := State{
		Active:       true,
		URL:          s.url,
		Title:        s.title,
		HumanControl: s.controller != 0,
		ControllerID: s.controller,
	}
	if s.help != nil {
		st.HelpReason = s.help.reason
	}
	return st
}

// Subscribe streams screencast frames and state changes, the current state and the latest frame
// first. Both channels
// keep only the latest value for a slow reader and are never closed; after the session closes the
// last state is inactive. The screencast runs while at least one subscription is open.
func (s *Session) Subscribe() (frames <-chan []byte, states <-chan State, cancel func()) {
	sub := &subscriber{frames: make(chan []byte, 1), states: make(chan State, 1)}

	s.castMu.Lock()
	s.frameMu.Lock()
	s.setSubs(append(slices.Clone(s.loadSubs()), sub))
	if s.lastFrame != nil {
		offerLatest(sub.frames, s.lastFrame)
	}
	s.frameMu.Unlock()
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if !closed && s.stopCast == nil {
		stop, err := s.page.StartScreencast(s.castCtx, s.fanOutFrame)
		if err != nil {
			logrus.WithError(err).Warn("failed to start browser screencast")
		} else {
			s.stopCast = stop
		}
	}
	s.castMu.Unlock()

	s.pubMu.Lock()
	offerLatest(sub.states, s.State())
	s.pubMu.Unlock()

	var once sync.Once
	return sub.frames, sub.states, func() {
		once.Do(func() { s.unsubscribe(sub) })
	}
}

func (s *Session) unsubscribe(sub *subscriber) {
	s.castMu.Lock()
	defer s.castMu.Unlock()
	rest := slices.DeleteFunc(slices.Clone(s.loadSubs()), func(x *subscriber) bool { return x == sub })
	s.setSubs(rest)
	if len(rest) == 0 && s.stopCast != nil {
		s.stopCast()
		s.stopCast = nil
		s.frameMu.Lock()
		s.lastFrame = nil
		s.frameMu.Unlock()
	}
}

func (s *Session) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.done)
	s.stopGraceLocked()
	s.help = nil
	s.mu.Unlock()

	s.castMu.Lock()
	if s.stopCast != nil {
		s.stopCast()
		s.stopCast = nil
	}
	s.castMu.Unlock()
	s.castCancel()

	if err := s.page.Close(); err != nil {
		logrus.WithError(err).Warn("failed to close browser page")
	}
	s.publish(true)
}

// idle reports whether the agent drives the page with no help request pending.
func (s *Session) idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.controller == 0 && s.help == nil
}

func (s *Session) acquire(ctx context.Context) error {
	select {
	case s.ops <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrSessionClosed
	}
}

func (s *Session) checkController(userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrSessionClosed
	}
	if userID == 0 || s.controller != userID {
		return ErrNotController
	}
	return nil
}

// refreshLocation is bounded on its own: a page whose main thread never yields would otherwise
// hold the turn, and lock the human out, for as long as the caller's context lives.
func (s *Session) refreshLocation(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, s.refreshTimeout)
	defer cancel()
	url, title, err := s.page.Location(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	changed := url != s.url || title != s.title
	s.url, s.title = url, title
	s.mu.Unlock()
	if changed {
		s.publish(false)
	}
}

func (s *Session) returnToAgentLocked() {
	s.stopGraceLocked()
	s.controller = 0
	close(s.agentTurn)
}

func (s *Session) resolveHelpLocked(note string) {
	s.help.note <- note
	s.help = nil
}

// stopGraceLocked also invalidates a timer that has fired but not yet taken the lock.
func (s *Session) stopGraceLocked() {
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	s.graceGen++
}

// publish sends the current state to subscribers; notify also calls onChange, which is reserved
// for changes of control, help request and lifetime.
func (s *Session) publish(notify bool) {
	s.pubMu.Lock()
	st := s.State()
	for _, sub := range s.loadSubs() {
		offerLatest(sub.states, st)
	}
	s.pubMu.Unlock()
	if notify && s.onChange != nil {
		s.onChange()
	}
}

func (s *Session) fanOutFrame(frame []byte) {
	s.frameMu.Lock()
	defer s.frameMu.Unlock()
	s.lastFrame = frame
	for _, sub := range s.loadSubs() {
		offerLatest(sub.frames, frame)
	}
}

func (s *Session) loadSubs() []*subscriber {
	if p := s.subs.Load(); p != nil {
		return *p
	}
	return nil
}

func (s *Session) setSubs(subs []*subscriber) {
	s.subs.Store(&subs)
}

// offerLatest never blocks: with a single sender per channel, it replaces an unread value.
func offerLatest[T any](ch chan T, v T) {
	for {
		select {
		case ch <- v:
			return
		default:
		}
		select {
		case <-ch:
		default:
		}
	}
}
