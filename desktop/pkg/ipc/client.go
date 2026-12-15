package ipc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Client connects the thin UI process (or agent manager) to the per-user agent IPC server.
type Client struct {
	info         EndpointInfo
	conn         net.Conn
	writer       *bufio.Writer
	writeMu      sync.Mutex
	pendingMu    sync.Mutex
	pending      map[string]chan Envelope
	reqCounter   uint64
	onEvent      func(event string, data json.RawMessage)
	onDisconnect func(err error)
	closed       bool
	closeOnce    sync.Once
}

// Dial connects and authenticates against an IPC server endpoint.
func Dial(info EndpointInfo, subscribe bool, onEvent func(event string, data json.RawMessage), onDisconnect ...func(err error)) (*Client, EndpointInfo, error) {
	conn, err := net.DialTimeout("tcp", info.Addr, 2*time.Second)
	if err != nil {
		return nil, EndpointInfo{}, err
	}

	var discFn func(err error)
	if len(onDisconnect) > 0 {
		discFn = onDisconnect[0]
	}

	c := &Client{
		info:         info,
		conn:         conn,
		writer:       bufio.NewWriter(conn),
		pending:      make(map[string]chan Envelope),
		onEvent:      onEvent,
		onDisconnect: discFn,
	}

	go c.readLoop()

	var authInfo EndpointInfo
	err = c.callWithMethod("auth", info.Token, map[string]bool{"subscribe": subscribe}, &authInfo, 3*time.Second)
	if err != nil {
		c.Close()
		return nil, EndpointInfo{}, err
	}

	return c, authInfo, nil
}

func (c *Client) readLoop() {
	defer c.conn.Close()
	reader := bufio.NewReader(c.conn)

	var loopErr error
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			loopErr = err
			break
		}

		var env Envelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}

		switch env.Kind {
		case "resp":
			c.pendingMu.Lock()
			ch := c.pending[env.ID]
			if ch != nil {
				delete(c.pending, env.ID)
			}
			c.pendingMu.Unlock()
			if ch != nil {
				ch <- env
			}
		case "event":
			if c.onEvent != nil {
				c.onEvent(env.Event, env.Data)
			}
		}
	}

	c.pendingMu.Lock()
	wasClosed := c.closed
	c.closed = true
	for id, ch := range c.pending {
		ch <- Envelope{Kind: "resp", ID: id, Error: "ipc connection closed"}
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()

	if !wasClosed && c.onDisconnect != nil && loopErr != io.EOF {
		c.onDisconnect(loopErr)
	} else if !wasClosed && c.onDisconnect != nil {
		c.onDisconnect(io.EOF)
	}
}

// Call invokes an IPC method on the agent and decodes the JSON response into out.
func (c *Client) Call(method string, params interface{}, out interface{}) error {
	return c.callWithMethod(method, "", params, out, 15*time.Second)
}

func (c *Client) callWithMethod(method, token string, params interface{}, out interface{}, timeout time.Duration) error {
	id := fmt.Sprintf("req-%d", atomic.AddUint64(&c.reqCounter, 1))

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}

	ch := make(chan Envelope, 1)
	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return fmt.Errorf("ipc client closed")
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	env := Envelope{
		Kind:   "req",
		ID:     id,
		Method: method,
		Token:  token,
		Params: rawParams,
	}
	data, err := json.Marshal(env)
	if err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return err
	}

	c.writeMu.Lock()
	_, writeErr := c.writer.WriteString(string(data) + "\n")
	if writeErr == nil {
		writeErr = c.writer.Flush()
	}
	c.writeMu.Unlock()

	if writeErr != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return writeErr
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case resp := <-ch:
		if resp.Error != "" {
			return fmt.Errorf("%s", resp.Error)
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	case <-timer.C:
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return fmt.Errorf("ipc call %s timed out", method)
	}
}

// Close closes the IPC client connection.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.pendingMu.Lock()
		c.closed = true
		for id, ch := range c.pending {
			ch <- Envelope{Kind: "resp", ID: id, Error: "ipc client closed"}
			delete(c.pending, id)
		}
		c.pendingMu.Unlock()

		if c.conn != nil {
			_ = c.conn.Close()
		}
	})
}
