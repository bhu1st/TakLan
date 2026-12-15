package ipc

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
)

// MethodHandler processes an authenticated IPC request and returns a JSON-serializable result.
type MethodHandler func(params json.RawMessage) (interface{}, error)

// Server exposes a loopback TCP IPC endpoint for the per-user UI process.
type Server struct {
	info        EndpointInfo
	listener    net.Listener
	mu          sync.RWMutex
	subscribers map[*connSession]bool
	handlers    map[string]MethodHandler
	stopChan    chan struct{}
	stopOnce    sync.Once
}

type connSession struct {
	conn   net.Conn
	writer *bufio.Writer
	mu     sync.Mutex
	authed bool
	isUI   bool
}

func (s *connSession) send(env Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.writer.WriteString(string(data) + "\n"); err != nil {
		return err
	}
	return s.writer.Flush()
}

// NewServer creates a new IPC server bound to 127.0.0.1:0.
func NewServer(version, binaryHash string, pid int) (*Server, error) {
	token, err := GenerateToken()
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	srv := &Server{
		info: EndpointInfo{
			Addr:       ln.Addr().String(),
			Token:      token,
			PID:        pid,
			Version:    version,
			BinaryHash: binaryHash,
		},
		listener:    ln,
		subscribers: make(map[*connSession]bool),
		handlers:    make(map[string]MethodHandler),
		stopChan:    make(chan struct{}),
	}
	return srv, nil
}

// Info returns the endpoint metadata for writing to ipc.json.
func (s *Server) Info() EndpointInfo {
	return s.info
}

// Handle registers a named IPC method handler.
func (s *Server) Handle(method string, fn MethodHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = fn
}

// Start begins accepting local UI IPC connections.
func (s *Server) Start() {
	go func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				select {
				case <-s.stopChan:
					return
				default:
					log.Printf("[IPC] Accept error: %v", err)
					continue
				}
			}
			go s.serveConn(conn)
		}
	}()
}

// SubscriberCount returns the number of active UI subscribers connected to the agent.
func (s *Server) SubscriberCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := 0
	for sess := range s.subscribers {
		if sess.isUI {
			count++
		}
	}
	return count
}

// BroadcastEvent pushes a named event to all subscribed UI connections.
func (s *Server) BroadcastEvent(eventName string, data interface{}) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	env := Envelope{
		Kind:  "event",
		Event: eventName,
		Data:  raw,
	}

	s.mu.RLock()
	targets := make([]*connSession, 0, len(s.subscribers))
	for sess := range s.subscribers {
		if sess.isUI {
			targets = append(targets, sess)
		}
	}
	s.mu.RUnlock()

	for _, sess := range targets {
		_ = sess.send(env)
	}
}

func (s *Server) serveConn(conn net.Conn) {
	defer conn.Close()

	sess := &connSession{
		conn:   conn,
		writer: bufio.NewWriter(conn),
	}

	defer func() {
		s.mu.Lock()
		delete(s.subscribers, sess)
		s.mu.Unlock()
	}()

	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err != io.EOF {
				select {
				case <-s.stopChan:
				default:
					log.Printf("[IPC] Read error: %v", err)
				}
			}
			return
		}

		var req Envelope
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = sess.send(Envelope{Kind: "resp", Error: "invalid json"})
			continue
		}

		if !sess.authed {
			if req.Method != "auth" {
				_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Error: "unauthorized"})
				return
			}
			if subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.info.Token)) != 1 {
				_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Error: "invalid token"})
				return
			}

			var authParams struct {
				Subscribe bool `json:"subscribe"`
			}
			if len(req.Params) > 0 {
				_ = json.Unmarshal(req.Params, &authParams)
			}

			sess.authed = true
			sess.isUI = authParams.Subscribe

			s.mu.Lock()
			s.subscribers[sess] = true
			s.mu.Unlock()

			resBytes, _ := json.Marshal(s.info)
			_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Result: resBytes})
			continue
		}

		if req.Method == "ping" {
			resBytes, _ := json.Marshal(map[string]bool{"ok": true})
			_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Result: resBytes})
			continue
		}

		s.mu.RLock()
		handler := s.handlers[req.Method]
		s.mu.RUnlock()

		if handler == nil {
			_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Error: fmt.Sprintf("unknown method: %s", req.Method)})
			continue
		}

		result, callErr := handler(req.Params)
		if callErr != nil {
			_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Error: callErr.Error()})
			continue
		}
		var resBytes json.RawMessage
		if result != nil {
			resBytes, err = json.Marshal(result)
			if err != nil {
				_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Error: err.Error()})
				continue
			}
		}
		_ = sess.send(Envelope{Kind: "resp", ID: req.ID, Result: resBytes})
	}
}

// Stop closes the IPC listener and all active sessions.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopChan)
		if s.listener != nil {
			_ = s.listener.Close()
		}

		s.mu.Lock()
		sessions := make([]*connSession, 0, len(s.subscribers))
		for sess := range s.subscribers {
			sessions = append(sessions, sess)
		}
		s.subscribers = make(map[*connSession]bool)
		s.mu.Unlock()

		for _, sess := range sessions {
			_ = sess.conn.Close()
		}
	})
}
