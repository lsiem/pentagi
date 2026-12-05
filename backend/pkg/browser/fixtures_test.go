package browser

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakePage struct {
	mu       sync.Mutex
	calls    []string
	failWith error
	url      string
	title    string
	onFrame  func([]byte)
	casts    int
	stops    int
	hangLoc  bool

	navigations uint64
}

func (p *fakePage) Navigations() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.navigations
}

func (p *fakePage) record(ctx context.Context, call string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	p.calls = append(p.calls, call)
	return p.failWith
}

func (p *fakePage) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func (p *fakePage) setLocation(url, title string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.url, p.title = url, title
}

func (p *fakePage) pushFrame(frame []byte) {
	p.mu.Lock()
	onFrame := p.onFrame
	p.mu.Unlock()
	if onFrame != nil {
		onFrame(frame)
	}
}

func (p *fakePage) screencasts() (started, stopped int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.casts, p.stops
}

func (p *fakePage) Navigate(ctx context.Context, url string) error {
	if err := p.record(ctx, "Navigate "+url); err != nil {
		return err
	}
	p.setLocation(url, "")
	return nil
}

func (p *fakePage) Back(ctx context.Context) error   { return p.record(ctx, "Back") }
func (p *fakePage) Reload(ctx context.Context) error { return p.record(ctx, "Reload") }

func (p *fakePage) Location(ctx context.Context) (string, string, error) {
	p.mu.Lock()
	hang := p.hangLoc
	p.mu.Unlock()
	if hang {
		<-ctx.Done()
		return "", "", ctx.Err()
	}
	if err := p.record(ctx, "Location"); err != nil {
		return "", "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.url, p.title, nil
}

func (p *fakePage) Elements(ctx context.Context) ([]Element, string, error) {
	return nil, "", p.record(ctx, "Elements")
}

func (p *fakePage) Click(ctx context.Context, nodeID int64) error {
	return p.record(ctx, fmt.Sprintf("Click %d", nodeID))
}

func (p *fakePage) Type(ctx context.Context, nodeID int64, text string) error {
	return p.record(ctx, fmt.Sprintf("Type %d %s", nodeID, text))
}

func (p *fakePage) Select(ctx context.Context, nodeID int64, value string) error {
	return p.record(ctx, fmt.Sprintf("Select %d %s", nodeID, value))
}

func (p *fakePage) Press(ctx context.Context, key string) error {
	return p.record(ctx, "Press "+key)
}

func (p *fakePage) Scroll(ctx context.Context, deltaY float64) error {
	return p.record(ctx, fmt.Sprintf("Scroll %g", deltaY))
}

func (p *fakePage) Screenshot(ctx context.Context) ([]byte, error) {
	if err := p.record(ctx, "Screenshot"); err != nil {
		return nil, err
	}
	return []byte("png"), nil
}

func (p *fakePage) StartScreencast(ctx context.Context, onFrame func(jpeg []byte)) (func(), error) {
	if err := p.record(ctx, "StartScreencast"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onFrame = onFrame
	p.casts++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.onFrame = nil
		p.stops++
	}, nil
}

func (p *fakePage) DispatchMouse(ctx context.Context, ev MouseEvent) error {
	return p.record(ctx, "DispatchMouse")
}

func (p *fakePage) DispatchWheel(ctx context.Context, ev WheelEvent) error {
	return p.record(ctx, "DispatchWheel")
}

func (p *fakePage) DispatchKey(ctx context.Context, ev KeyEvent) error {
	return p.record(ctx, "DispatchKey")
}

func (p *fakePage) InsertText(ctx context.Context, text string) error {
	return p.record(ctx, "InsertText")
}

func (p *fakePage) Close() error {
	return p.record(context.Background(), "Close")
}

type fakeDriver struct {
	mu    sync.Mutex
	pages []*fakePage
}

func (d *fakeDriver) NewPage(ctx context.Context) (Page, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	page := &fakePage{}
	d.pages = append(d.pages, page)
	return page, nil
}

func (d *fakeDriver) Close() error { return nil }

func (d *fakeDriver) Pages() []*fakePage {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*fakePage(nil), d.pages...)
}

const (
	testGrace     = 50 * time.Millisecond
	testHelpOwner = "flow"
)

type doResult struct {
	intervention Intervention
	err          error
}

type helpResult struct {
	note string
	err  error
}

func newTestSession(t *testing.T) (*Session, *fakePage, *atomic.Int64) {
	t.Helper()
	page := &fakePage{}
	var changes atomic.Int64
	s := newSession(page, testGrace, func() { changes.Add(1) })
	t.Cleanup(s.close)
	return s, page, &changes
}

func startDo(ctx context.Context, s *Session, calls *atomic.Int64) <-chan doResult {
	out := make(chan doResult, 1)
	go func() {
		intervention, err := s.Do(ctx, func(Page) error {
			calls.Add(1)
			return nil
		})
		out <- doResult{intervention, err}
	}()
	return out
}

func startHelp(ctx context.Context, s *Session, reason string) <-chan helpResult {
	out := make(chan helpResult, 1)
	go func() {
		note, err := s.RequestHelp(ctx, testHelpOwner, reason)
		out <- helpResult{note, err}
	}()
	return out
}

func awaitDo(t *testing.T, ch <-chan doResult) doResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(2 * time.Second):
		t.Fatal("Do did not return within 2s")
		return doResult{}
	}
}

func awaitHelp(t *testing.T, ch <-chan helpResult) helpResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(2 * time.Second):
		t.Fatal("RequestHelp did not return within 2s")
		return helpResult{}
	}
}

func assertStillBlocked[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("%s returned while it should block: %+v", what, r)
	case <-time.After(100 * time.Millisecond):
	}
}

func waitForState(t *testing.T, s *Session, reason string, cond func(State) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond(s.State()) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after 2s waiting for %s; state %+v", reason, s.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitForHelpReason(t *testing.T, s *Session, reason string) {
	t.Helper()
	waitForState(t, s, "help reason "+reason, func(st State) bool { return st.HelpReason == reason })
}
