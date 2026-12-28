// Package sshtest runs an in-process SSH server on a loopback port for tests.
// It authenticates one user key, forwards direct-tcpip channels to loopback
// addresses, and serves session channels with a line-oriented test terminal or
// a caller-supplied exec handler. It never runs a command on its own.
package sshtest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	waitTimeout  = 5 * time.Second
	pollInterval = 10 * time.Millisecond
	// A forward copies in both directions.
	copyDirections = 2
)

// ExecFunc serves one exec request. ctx ends when the client closes the
// channel; signals receives the names of signals the client requests, as an
// SSH server delivers them. The returned status is sent as exit-status.
type ExecFunc func(ctx context.Context, command string, channel ssh.Channel, signals <-chan string) uint32

const signalQueue = 4

// Options configures a server. HostKey, User, and ClientKey or Password are required.
// Reject, when set, refuses matching exec requests before Exec runs.
// Gate, when set, runs before the server acts on an event: "session" before
// accepting a session channel, "global" before answering a connection-level
// request, and the request type, such as "pty-req" or "exec", before handling
// a session request. Blocking in Gate delays that answer; its context ends
// when the server stops.
type Options struct {
	HostKey   ssh.Signer
	ClientKey ssh.PublicKey
	Exec      ExecFunc
	Reject    func(command string) bool
	Gate      func(ctx context.Context, event string)
	User      string
	// Password, when set, is accepted for User instead of ClientKey.
	Password string
	// Version replaces the server identification string, such as
	// "SSH-2.0-OpenSSH_for_Windows_9.5".
	Version string
}

// Server is a running test server. Its counters are safe for concurrent use.
type Server struct {
	listener      net.Listener
	config        *ssh.ServerConfig
	exec          ExecFunc
	reject        func(string) bool
	gate          func(context.Context, string)
	stop          context.Context
	cancel        context.CancelFunc
	frozen        chan struct{}
	requests      []string
	conns         map[net.Conn]struct{}
	commands      []string
	size          [2]uint32
	term          string
	wg            sync.WaitGroup
	mu            sync.Mutex
	accepted      atomic.Int64
	authenticated atomic.Int64
	sessions      atomic.Int64
	opened        atomic.Int64
	forwards      atomic.Int64
	globals       atomic.Int64
}

// NewSigner returns a fresh Ed25519 signer.
func NewSigner(t testing.TB) ssh.Signer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// Start listens on 127.0.0.1 and stops the server when the test ends.
func Start(t testing.TB, options *Options) *Server {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop, cancel := context.WithCancel(context.Background())
	s := &Server{
		listener: listener, exec: options.Exec, reject: options.Reject, gate: options.Gate,
		stop: stop, cancel: cancel, conns: make(map[net.Conn]struct{}),
	}
	var wanted []byte
	if options.ClientKey != nil {
		wanted = options.ClientKey.Marshal()
	}
	s.config = &ssh.ServerConfig{
		PublicKeyCallback: func(metadata ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if metadata.User() != options.User || wanted == nil || !bytes.Equal(key.Marshal(), wanted) {
				return nil, errors.New("unexpected test identity")
			}
			s.authenticated.Add(1)
			return &ssh.Permissions{}, nil
		},
	}
	if options.Password != "" {
		s.config.PublicKeyCallback = nil
		s.config.PasswordCallback = func(metadata ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if metadata.User() != options.User || string(password) != options.Password {
				return nil, errors.New("unexpected test password")
			}
			s.authenticated.Add(1)
			return &ssh.Permissions{}, nil
		}
	}
	s.config.ServerVersion = options.Version
	s.config.AddHostKey(options.HostKey)
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(s.close)
	return s
}

// Address returns the listening host:port.
func (s *Server) Address() string { return s.listener.Addr().String() }

// Port returns the listening port.
func (s *Server) Port() uint16 {
	_, text, err := net.SplitHostPort(s.Address())
	if err != nil {
		return 0
	}
	port, err := strconv.ParseUint(text, 10, 16)
	if err != nil {
		return 0
	}
	return uint16(port)
}

// Accepted counts TCP connections, Authenticated successful logins.
func (s *Server) Accepted() int64      { return s.accepted.Load() }
func (s *Server) Authenticated() int64 { return s.authenticated.Load() }

// Sessions counts open session channels, Forwards opened direct-tcpip channels.
func (s *Server) Sessions() int64 { return s.sessions.Load() }
func (s *Server) Forwards() int64 { return s.forwards.Load() }

// GlobalRequests counts connection-level requests, such as keepalives.
func (s *Server) GlobalRequests() int64 { return s.globals.Load() }

// Commands returns the exec command lines received so far.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

// Terminal returns the last requested TERM and rows x columns.
func (s *Server) Terminal() (string, uint32, uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.term, s.size[0], s.size[1]
}

// Requests returns the session request types received so far, in order.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Freeze stops the server from processing anything it receives, as a stalled
// network or a suspended host would, until Thaw.
func (s *Server) Freeze() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen == nil {
		s.frozen = make(chan struct{})
	}
}

// Thaw resumes processing after Freeze.
func (s *Server) Thaw() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen != nil {
		close(s.frozen)
		s.frozen = nil
	}
}

func (s *Server) waitThaw() {
	s.mu.Lock()
	frozen := s.frozen
	s.mu.Unlock()
	if frozen != nil {
		select {
		case <-frozen:
		case <-s.stop.Done():
		}
	}
}

func (s *Server) pass(event string) {
	if s.gate != nil {
		s.gate(s.stop, event)
	}
}

// freezable delays received data while the server is frozen.
type freezable struct {
	net.Conn

	server *Server
}

func (c *freezable) Read(data []byte) (int, error) {
	n, err := c.Conn.Read(data)
	c.server.waitThaw()
	return n, err
}

// Conns counts the TCP connections that are open now.
func (s *Server) Conns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// Drop closes every accepted TCP connection without an SSH disconnect.
func (s *Server) Drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		_ = conn.Close()
	}
}

// WaitSettled fails the test unless opened session channels were accepted
// in total and all of them have closed before a deadline.
func (s *Server) WaitSettled(t testing.TB, opened int64) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for s.opened.Load() != opened || s.Sessions() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("session channels opened %d (want %d), open %d", s.opened.Load(), opened, s.Sessions())
		}
		time.Sleep(pollInterval)
	}
}

// WaitSessions fails the test unless exactly want session channels are open
// before a deadline.
func (s *Server) WaitSessions(t testing.TB, want int64) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for s.Sessions() != want {
		if time.Now().After(deadline) {
			t.Fatalf("open SSH sessions = %d, want %d", s.Sessions(), want)
		}
		time.Sleep(pollInterval)
	}
}

func (s *Server) close() {
	s.cancel()
	_ = s.listener.Close()
	s.Drop()
	s.wg.Wait()
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.accepted.Add(1)
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(conn)
	}
}

func (s *Server) serve(raw net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, raw)
		s.mu.Unlock()
		_ = raw.Close()
	}()
	connection, channels, requests, err := ssh.NewServerConn(&freezable{Conn: raw, server: s}, s.config)
	if err != nil {
		return
	}
	defer connection.Close()
	go func() {
		for request := range requests {
			s.globals.Add(1)
			s.pass("global")
			if request.WantReply {
				_ = request.Reply(false, nil)
			}
		}
	}()
	var channelsDone sync.WaitGroup
	for incoming := range channels {
		switch incoming.ChannelType() {
		case "session":
			s.pass("session")
			channel, channelRequests, acceptErr := incoming.Accept()
			if acceptErr != nil {
				continue
			}
			s.sessions.Add(1)
			s.opened.Add(1)
			channelsDone.Go(func() {
				defer s.sessions.Add(-1)
				s.session(channel, channelRequests)
			})
		case "direct-tcpip":
			channelsDone.Go(func() { s.forward(incoming) })
		default:
			_ = incoming.Reject(ssh.UnknownChannelType, "unsupported")
		}
	}
	channelsDone.Wait()
}

func (s *Server) forward(incoming ssh.NewChannel) {
	var target struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if ssh.Unmarshal(incoming.ExtraData(), &target) != nil {
		_ = incoming.Reject(ssh.ConnectionFailed, "malformed")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	upstream, err := (&net.Dialer{}).DialContext(
		ctx, "tcp", net.JoinHostPort(target.Host, strconv.FormatUint(uint64(target.Port), 10)),
	)
	cancel()
	if err != nil {
		_ = incoming.Reject(ssh.ConnectionFailed, "unreachable")
		return
	}
	channel, requests, err := incoming.Accept()
	if err != nil {
		_ = upstream.Close()
		return
	}
	s.forwards.Add(1)
	go ssh.DiscardRequests(requests)
	copied := make(chan struct{}, copyDirections)
	go func() { _, _ = io.Copy(upstream, channel); copied <- struct{}{} }()
	go func() { _, _ = io.Copy(channel, upstream); copied <- struct{}{} }()
	<-copied
	_ = upstream.Close()
	_ = channel.Close()
	<-copied
}

type sessionState struct {
	ctx     context.Context
	cancel  context.CancelFunc
	channel ssh.Channel
	signals chan string
	// start runs the accepted shell or exec once its reply is sent: as sshd
	// does, the answer reaches the client before any output or exit status.
	start    func()
	running  sync.WaitGroup
	started  bool
	terminal bool
}

func (s *Server) session(channel ssh.Channel, requests <-chan *ssh.Request) {
	ctx, cancel := context.WithCancel(context.Background())
	state := &sessionState{ctx: ctx, cancel: cancel, channel: channel, signals: make(chan string, signalQueue)}
	defer func() {
		cancel()
		state.running.Wait()
		_ = channel.Close()
	}()
	for request := range requests {
		s.mu.Lock()
		s.requests = append(s.requests, request.Type)
		s.mu.Unlock()
		s.pass(request.Type)
		ok := s.request(state, request)
		if request.WantReply {
			_ = request.Reply(ok, nil)
		}
		if state.start != nil {
			state.running.Go(state.start)
			state.start = nil
		}
	}
}

func (s *Server) request(state *sessionState, request *ssh.Request) bool {
	switch request.Type {
	case "pty-req":
		var pty struct {
			Term                         string
			Columns, Rows, Width, Height uint32
			Modes                        string
		}
		if ssh.Unmarshal(request.Payload, &pty) != nil {
			return false
		}
		s.mu.Lock()
		s.term, s.size = pty.Term, [2]uint32{pty.Rows, pty.Columns}
		s.mu.Unlock()
		state.terminal = true
		return true
	case "window-change":
		var size struct{ Columns, Rows, Width, Height uint32 }
		if ssh.Unmarshal(request.Payload, &size) != nil {
			return false
		}
		s.mu.Lock()
		s.size = [2]uint32{size.Rows, size.Columns}
		s.mu.Unlock()
		return true
	case "signal":
		var signal struct{ Name string }
		if ssh.Unmarshal(request.Payload, &signal) != nil {
			return false
		}
		select {
		case state.signals <- signal.Name:
		default:
		}
		return true
	case "shell":
		if state.started || !state.terminal {
			return false
		}
		state.started = true
		state.start = func() { s.terminal(state.channel) }
		return true
	case "exec":
		return s.startExec(state, request.Payload)
	default:
		return false
	}
}

func (s *Server) startExec(state *sessionState, payload []byte) bool {
	var command struct{ Command string }
	if state.started || ssh.Unmarshal(payload, &command) != nil {
		return false
	}
	s.mu.Lock()
	s.commands = append(s.commands, command.Command)
	s.mu.Unlock()
	if s.exec == nil || s.reject != nil && s.reject(command.Command) {
		return false
	}
	state.started = true
	state.start = func() {
		status := s.exec(state.ctx, command.Command, state.channel, state.signals)
		_, _ = state.channel.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{status}))
		_ = state.channel.Close()
	}
	return true
}

// terminal answers lines: "exit N" exits with N, "signal NAME" reports a
// signal, "noexit" closes without a status, "size" prints the terminal size,
// and any other line is echoed. EOF exits with status 0.
func (s *Server) terminal(channel ssh.Channel) {
	defer channel.Close()
	reader := bufio.NewReader(channel)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			exitStatus(channel, 0)
			return
		}
		line = strings.TrimRight(line, "\r\n")
		command, argument, _ := strings.Cut(line, " ")
		switch command {
		case "exit":
			status, _ := strconv.ParseUint(argument, 10, 32)
			exitStatus(channel, uint32(status))
			return
		case "signal":
			_, _ = channel.SendRequest("exit-signal", false, ssh.Marshal(&struct {
				Signal     string
				CoreDumped bool
				Error      string
				Lang       string
			}{Signal: argument}))
			return
		case "noexit":
			return
		case "size":
			_, rows, columns := s.Terminal()
			_, _ = io.WriteString(channel, "size "+strconv.FormatUint(uint64(rows), 10)+"x"+
				strconv.FormatUint(uint64(columns), 10)+"\n")
		default:
			_, _ = io.WriteString(channel, "echo "+line+"\n")
		}
	}
}

func exitStatus(channel ssh.Channel, status uint32) {
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{status}))
}
