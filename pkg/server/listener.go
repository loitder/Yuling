package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const unixSocketProbeTimeout = 100 * time.Millisecond

var (
	// ErrServerClosed is returned by Listen after the server has been stopped.
	ErrServerClosed = errors.New("server: closed")

	// ErrSocketInUse is returned when a Unix socket path is held by a live listener.
	ErrSocketInUse = errors.New("server: unix socket already in use")
)

// listener owns a server's net.Listener so it can be bound early (fail fast,
// or before announcing the address to peers) and served later by Run.
// It is embedded by HTTPServer and GRPCServer.
type listener struct {
	network string
	addr    string

	mu      sync.Mutex
	ln      *managedListener
	started bool
	stopped bool
}

// Listen idempotently binds the configured listener and returns its address.
func (l *listener) Listen() (net.Addr, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.stopped {
		return nil, ErrServerClosed
	}
	if l.ln == nil {
		ln, err := listen(l.network, l.addr)
		if err != nil {
			return nil, err
		}
		l.ln = ln
	}
	return l.ln.Addr(), nil
}

// take hands the bound listener (binding it if needed) to Run. It returns
// nil, nil if the server was stopped before Run started.
func (l *listener) take() (*managedListener, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.stopped {
		return nil, nil
	}
	if l.ln == nil {
		ln, err := listen(l.network, l.addr)
		if err != nil {
			return nil, err
		}
		l.ln = ln
	}
	ln := l.ln
	l.ln = nil
	l.started = true
	return ln, nil
}

// stop marks the listener stopped and reports whether Run had started.
// If Run never started, any pre-bound listener is closed.
func (l *listener) stop() (started bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.stopped = true
	if !l.started && l.ln != nil {
		_ = l.ln.Close()
		l.ln = nil
	}
	return l.started
}

// closeUnusedListener releases a pre-bound listener that Run never took.
func (l *listener) closeUnusedListener() {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.started && l.ln != nil {
		_ = l.ln.Close()
		l.ln = nil
	}
}

// managedListener unlinks its Unix socket path on Close.
type managedListener struct {
	net.Listener
	display    string
	unlinkPath string
	closeOnce  sync.Once
	closeErr   error
}

func (l *managedListener) Close() error {
	l.closeOnce.Do(func() {
		l.closeErr = l.Listener.Close()
		if l.unlinkPath != "" {
			_ = os.Remove(l.unlinkPath)
		}
	})
	return l.closeErr
}

func listen(network, addr string) (*managedListener, error) {
	switch network {
	case "unix":
		if err := prepareUnixSocket(addr); err != nil {
			return nil, err
		}
		ln, err := net.Listen("unix", addr)
		if err != nil {
			return nil, fmt.Errorf("bind unix socket %s: %w", addr, err)
		}
		if err := os.Chmod(addr, 0o660); err != nil {
			_ = ln.Close()
			_ = os.Remove(addr)
			return nil, fmt.Errorf("chmod unix socket %s: %w", addr, err)
		}
		return &managedListener{Listener: ln, display: "unix://" + addr, unlinkPath: addr}, nil

	case "tcp", "tcp4", "tcp6":
		ln, err := net.Listen(network, addr)
		if err != nil {
			return nil, fmt.Errorf("bind %s listener %s: %w", network, addr, err)
		}
		return &managedListener{Listener: ln, display: ln.Addr().String()}, nil

	default:
		return nil, fmt.Errorf("unsupported network %q (must be one of tcp, tcp4, tcp6, unix)", network)
	}
}

func prepareUnixSocket(sockPath string) error {
	parent := filepath.Dir(sockPath)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create socket parent directory %s: %w", parent, err)
	}
	info, err := os.Lstat(sockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat existing path %s: %w", sockPath, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove non-socket file at %s", sockPath)
	}
	if conn, dialErr := net.DialTimeout("unix", sockPath, unixSocketProbeTimeout); dialErr == nil {
		_ = conn.Close()
		return fmt.Errorf("%w: %s", ErrSocketInUse, sockPath)
	}
	if err := os.Remove(sockPath); err != nil {
		return fmt.Errorf("remove stale socket %s: %w", sockPath, err)
	}
	return nil
}
