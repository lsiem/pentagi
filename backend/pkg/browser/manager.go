package browser

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

const defaultDisconnectGrace = 60 * time.Second

var (
	ErrSessionLimit = errors.New("browser session limit reached")

	errNotConfigured = errors.New("browser service is not configured")
)

type Driver interface {
	NewPage(ctx context.Context) (Page, error) // isolated context, 1280×800
	Close() error
}

type Option func(*Manager)

func WithDisconnectGrace(d time.Duration) Option {
	return func(m *Manager) { m.grace = d }
}

type managedSession struct {
	session *Session
	lastUse uint64
}

// Manager keeps one Session per flow, created on first Acquire. A nil Manager, or one without a
// driver, is disabled. Sessions are closed only after mu is released: closing calls onChange, which
// may read the manager.
type Manager struct {
	driver      Driver
	maxSessions int
	grace       time.Duration
	onChange    atomic.Pointer[func(flowID int64)]

	mu       sync.Mutex
	sessions map[int64]*managedSession
	useClock uint64
}

func NewManager(driver Driver, maxSessions int, opts ...Option) *Manager {
	m := &Manager{
		driver:      driver,
		maxSessions: maxSessions,
		grace:       defaultDisconnectGrace,
		sessions:    make(map[int64]*managedSession),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

func (m *Manager) Enabled() bool {
	return m != nil && m.driver != nil
}

// SetOnChange registers fn for changes of control, help request and session lifetime.
func (m *Manager) SetOnChange(fn func(flowID int64)) {
	m.onChange.Store(&fn)
}

// Acquire returns the flow's session, creating it if needed. At the cap it closes the least
// recently used session the agent drives with no help pending; with none, it fails with
// ErrSessionLimit.
func (m *Manager) Acquire(ctx context.Context, flowID int64) (*Session, error) {
	if !m.Enabled() {
		return nil, errNotConfigured
	}

	if s, ok := m.Get(flowID); ok {
		return s, nil
	}
	m.mu.Lock()
	_, err := m.evictionVictimLocked()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}

	page, err := m.driver.NewPage(ctx)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if existing, ok := m.sessions[flowID]; ok {
		existing.lastUse = m.tickLocked()
		m.mu.Unlock()
		closePage(page)
		return existing.session, nil
	}
	victim, err := m.evictionVictimLocked()
	if err != nil {
		m.mu.Unlock()
		closePage(page)
		return nil, err
	}
	var evicted *Session
	if victim != 0 {
		evicted = m.sessions[victim].session
		delete(m.sessions, victim)
	}
	s := newSession(page, m.grace, func() { m.notify(flowID) })
	m.sessions[flowID] = &managedSession{session: s, lastUse: m.tickLocked()}
	m.mu.Unlock()

	if evicted != nil {
		evicted.close()
	}
	m.notify(flowID)
	return s, nil
}

func (m *Manager) Get(flowID int64) (*Session, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ms, ok := m.sessions[flowID]
	if !ok {
		return nil, false
	}
	ms.lastUse = m.tickLocked()
	return ms.session, true
}

func (m *Manager) State(flowID int64) State {
	if m == nil {
		return State{}
	}
	m.mu.Lock()
	ms, ok := m.sessions[flowID]
	m.mu.Unlock()
	if !ok {
		return State{}
	}
	return ms.session.State()
}

func (m *Manager) ResolveHelp(flowID int64, owner, note string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	ms, ok := m.sessions[flowID]
	m.mu.Unlock()
	return ok && ms.session.ResolveHelp(owner, note)
}

// Discard closes the flow's session and forgets it; the next Acquire creates a fresh one.
func (m *Manager) Discard(flowID int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	ms, ok := m.sessions[flowID]
	delete(m.sessions, flowID)
	m.mu.Unlock()
	if ok {
		ms.session.close()
	}
}

// evictionVictimLocked returns 0 while there is room, the flow to evict at the cap, or
// ErrSessionLimit when every session is held by a human or waits for help.
func (m *Manager) evictionVictimLocked() (int64, error) {
	if m.maxSessions <= 0 || len(m.sessions) < m.maxSessions {
		return 0, nil
	}
	var victim int64
	var oldest uint64
	for flowID, ms := range m.sessions {
		if !ms.session.idle() {
			continue
		}
		if victim == 0 || ms.lastUse < oldest {
			victim, oldest = flowID, ms.lastUse
		}
	}
	if victim == 0 {
		return 0, ErrSessionLimit
	}
	return victim, nil
}

func (m *Manager) tickLocked() uint64 {
	m.useClock++
	return m.useClock
}

func (m *Manager) notify(flowID int64) {
	if fn := m.onChange.Load(); fn != nil && *fn != nil {
		(*fn)(flowID)
	}
}

func closePage(page Page) {
	if err := page.Close(); err != nil {
		logrus.WithError(err).Warn("failed to close browser page")
	}
}
