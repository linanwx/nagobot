package extagent

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/linanwx/nagobot/logger"
)

// DialFunc opens a new agent connection.
type DialFunc func(ctx context.Context) (Conn, error)

// Pool keeps one live agent process per nagobot session key, so consecutive
// turns of a subagent reuse the same agent session (and its prompt cache)
// instead of paying a process start and a session/load each time. Idle
// processes are closed after the idle timeout; the session id survives in
// meta.json, so the next turn resumes it.
type Pool struct {
	mu      sync.Mutex
	entries map[string]*poolEntry
	busy    int
}

type poolEntry struct {
	conn  Conn
	inUse bool
	timer *time.Timer
}

// NewPool returns an empty pool.
func NewPool() *Pool {
	return &Pool{entries: map[string]*poolEntry{}}
}

// Lease is a connection checked out for one turn.
type Lease struct {
	Conn  Conn
	pool  *Pool
	key   string
	fresh bool
}

// Fresh reports whether this lease started a new process (as opposed to
// reusing a live one).
func (l *Lease) Fresh() bool { return l.fresh }

// Acquire returns the live connection for key, or dials one. maxConcurrent
// bounds how many turns may run at once across all keys; a call over the
// limit fails with ErrBusy rather than queuing, because the caller is a
// thread turn and its own queue is the right place to wait.
func (p *Pool) Acquire(ctx context.Context, key string, maxConcurrent int, dial DialFunc) (*Lease, error) {
	p.mu.Lock()
	e := p.entries[key]
	if e != nil && e.inUse {
		p.mu.Unlock()
		return nil, fmt.Errorf("external agent for %s is already running a turn", key)
	}
	if maxConcurrent > 0 && p.busy >= maxConcurrent {
		p.mu.Unlock()
		return nil, ErrBusy
	}
	p.busy++
	if e != nil {
		if e.timer != nil {
			e.timer.Stop()
		}
		if e.conn.Alive() {
			e.inUse = true
			p.mu.Unlock()
			return &Lease{Conn: e.conn, pool: p, key: key}, nil
		}
		delete(p.entries, key)
	}
	p.mu.Unlock()

	conn, err := dial(ctx)
	if err != nil {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
		return nil, err
	}
	p.mu.Lock()
	p.entries[key] = &poolEntry{conn: conn, inUse: true}
	p.mu.Unlock()
	return &Lease{Conn: conn, pool: p, key: key, fresh: true}, nil
}

// Release returns the connection to the pool and arms its idle timer. A dead
// connection is dropped.
func (l *Lease) Release(idle time.Duration) {
	p := l.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy--
	e := p.entries[l.key]
	if e == nil || e.conn != l.Conn {
		return
	}
	e.inUse = false
	if !e.conn.Alive() {
		delete(p.entries, l.key)
		return
	}
	conn := e.conn
	key := l.key
	e.timer = time.AfterFunc(idle, func() {
		p.mu.Lock()
		cur := p.entries[key]
		if cur == nil || cur.conn != conn || cur.inUse {
			p.mu.Unlock()
			return
		}
		delete(p.entries, key)
		p.mu.Unlock()
		logger.Info("external agent idle, closing", "session", key)
		_ = conn.Close()
	})
}

// Discard closes the leased connection and forgets it, e.g. after a protocol
// error that leaves its state unknown.
func (l *Lease) Discard() {
	p := l.pool
	p.mu.Lock()
	p.busy--
	if e := p.entries[l.key]; e != nil && e.conn == l.Conn {
		delete(p.entries, l.key)
	}
	p.mu.Unlock()
	_ = l.Conn.Close()
}

// CloseAll terminates every pooled process. Called at daemon shutdown.
func (p *Pool) CloseAll() {
	p.mu.Lock()
	entries := p.entries
	p.entries = map[string]*poolEntry{}
	p.mu.Unlock()
	for _, e := range entries {
		if e.timer != nil {
			e.timer.Stop()
		}
		_ = e.conn.Close()
	}
}
