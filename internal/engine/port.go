package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"time"
)

// PortTaken is the wording of a start refused over a port another process holds; a caller that only has
// Status.LastErr finds the case by it.
const PortTaken = "is in use by another process"

// ErrPort marks a start refused over its port — taken, or its listener unknown. Nothing shows that the binary or the
// model it was to run is at fault.
var ErrPort = errors.New("engine: port refused")

const (
	// maxPortTries bounds the children one start attempt spawns when each loses its port to another process
	// between the choice and the bind.
	maxPortTries = 3
	dialTimeout  = 500 * time.Millisecond
)

type portTakenError struct {
	port int
	env  string // the variable that moves the port; "" for none
	// unseen: the port answered and the child was not its listener, which a child that just died also gives, so this
	// alone is not ErrPort. The start attempt reports a plain portTakenError once the port still answers without it.
	unseen bool
}

func (e *portTakenError) Error() string {
	msg := fmt.Sprintf("port %d %s", e.port, PortTaken)
	if e.env != "" {
		msg += "; set " + e.env + " to a free port"
	}
	return msg
}

func (e *portTakenError) Unwrap() error {
	if e.unseen {
		return nil
	}
	return ErrPort
}

// portUnknownError is a start refused because who listens on its port could not be read.
type portUnknownError struct {
	port int
	err  error
}

func (e *portUnknownError) Error() string {
	return fmt.Sprintf("cannot tell who listens on port %d: %v", e.port, e.err)
}

func (e *portUnknownError) Unwrap() []error { return []error{ErrPort, e.err} }

func loopback(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// listening reports whether something accepts connections on the loopback port. It connects and sends nothing, and
// it also sees a wildcard listener, which a bind of 127.0.0.1 can succeed beside on macOS.
func listening(port int) bool {
	conn, err := net.DialTimeout("tcp", loopback(port), dialTimeout)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	// A TCP self-connect (the source port drawn equals the destination) is not a listener.
	return conn.LocalAddr().String() != conn.RemoteAddr().String()
}

func portFree(port int) bool {
	if listening(port) {
		return false
	}
	ln, err := net.Listen("tcp", loopback(port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// pickPort is the port of the next child: the configured one while it is free, else — unless it was set
// explicitly — a free port that is none of the Reserved ones. It is asked before every spawn.
func (s *Supervisor) pickPort() (int, error) {
	want := s.cfg.Port
	if len(s.cfg.ExtraFiles) > 0 {
		return want, nil // the child inherits an already bound socket (tests): there is nothing to choose
	}
	// An explicit port is the user's choice, so Reserved does not move it: config refuses the collisions it must,
	// and a sibling still on its default moves away from this one.
	if portFree(want) && (s.cfg.PortPinned || !slices.Contains(s.cfg.Reserved, want)) {
		return want, nil
	}
	if s.cfg.PortPinned {
		return 0, &portTakenError{port: want, env: s.cfg.PortVar}
	}
	// Listeners stay open until a port is chosen, so a rejected one is not handed out again.
	var held []net.Listener
	defer func() {
		for _, ln := range held {
			_ = ln.Close()
		}
	}()
	for range len(s.cfg.Reserved) + 2 {
		ln, err := net.Listen("tcp", loopback(0))
		if err != nil {
			return 0, fmt.Errorf("engine: no free loopback port: %w", err)
		}
		held = append(held, ln)
		addr, ok := ln.Addr().(*net.TCPAddr)
		if ok && addr.Port != want && !slices.Contains(s.cfg.Reserved, addr.Port) {
			s.log.Warn("engine: the default port is taken; using a free one",
				slog.Int("default_port", want), slog.Int("port", addr.Port))
			return addr.Port, nil
		}
	}
	return 0, fmt.Errorf("engine: no free loopback port outside %v", s.cfg.Reserved)
}

// childListens reports whether the listener on c's port is c. Nothing listening yet is (false, nil); a listener
// that is another process is an error, and so is an unreadable socket table (fails closed): nothing is sent to it.
func childListens(c *child) (bool, error) {
	if !listening(c.port) {
		return false, nil
	}
	pids, err := listenerPIDs(c.port)
	if err != nil {
		return false, &portUnknownError{port: c.port, err: err}
	}
	if !slices.Contains(pids, c.cmd.Process.Pid) {
		return false, &portTakenError{port: c.port, unseen: true}
	}
	return true, nil
}
