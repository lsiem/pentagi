package browser

import (
	"context"
	"fmt"
	"sync"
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
