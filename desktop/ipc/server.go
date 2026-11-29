package ipc

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

type HandlerFunc func(client *ClientConn, params json.RawMessage) (any, *RPCError)

type Listener interface {
	Accept() (io.ReadWriteCloser, error)
	Close() error
}

type ClientConn struct {
	rw            io.ReadWriteCloser
	writeMu       sync.Mutex
	authenticated bool
	clientName    string
}

func (c *ClientConn) SendResponse(id string, result any, rpcErr *RPCError) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return WriteMessage(c.rw, Response{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
		Error:   rpcErr,
	})
}

func (c *ClientConn) SendNotification(method string, params any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return WriteMessage(c.rw, Notification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

func (c *ClientConn) Close() error {
	return c.rw.Close()
}

type Server struct {
	token    string
	ln       Listener
	handlers map[string]HandlerFunc
	helloFn  func(clientName string) (any, *RPCError)

	mu      sync.Mutex
	clients map[*ClientConn]struct{}
}

func NewServer(ln Listener, token string, helloFn func(clientName string) (any, *RPCError)) *Server {
	return &Server{
		token:    token,
		ln:       ln,
		handlers: make(map[string]HandlerFunc),
		helloFn:  helloFn,
		clients:  make(map[*ClientConn]struct{}),
	}
}

func (s *Server) Handle(method string, fn HandlerFunc) {
	s.handlers[method] = fn
}

func (s *Server) Serve() error {
	for {
		rw, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		cc := &ClientConn{rw: rw}
		go s.serveClient(cc)
	}
}

func (s *Server) Broadcast(method string, params any) {
	s.mu.Lock()
	list := make([]*ClientConn, 0, len(s.clients))
	for cc := range s.clients {
		list = append(list, cc)
	}
	s.mu.Unlock()

	for _, cc := range list {
		_ = cc.SendNotification(method, params)
	}
}

func (s *Server) Close() error {
	s.mu.Lock()
	for cc := range s.clients {
		_ = cc.Close()
	}
	s.mu.Unlock()
	return s.ln.Close()
}

func (s *Server) serveClient(cc *ClientConn) {
	defer func() {
		s.mu.Lock()
		delete(s.clients, cc)
		s.mu.Unlock()
		_ = cc.Close()
	}()

	for {
		raw, err := ReadMessage(cc.rw)
		if err != nil {
			return
		}
		var req Request
		if err := json.Unmarshal(raw, &req); err != nil {
			_ = cc.SendResponse("", nil, &RPCError{Code: "ERR_MALFORMED_REQUEST", Message: "invalid JSON"})
			return
		}

		if !cc.authenticated {
			if req.Method != "auth.hello" {
				_ = cc.SendResponse(req.ID, nil, &RPCError{Code: "ERR_UNAUTHORIZED", Message: "auth.hello required first"})
				return
			}
			var params struct {
				Token      string `json:"token"`
				ClientName string `json:"client_name"`
				IPCVersion int    `json:"ipc_version"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				_ = cc.SendResponse(req.ID, nil, &RPCError{Code: "ERR_UNAUTHORIZED", Message: "invalid auth.hello params"})
				return
			}
			if subtle.ConstantTimeCompare([]byte(params.Token), []byte(s.token)) != 1 {
				_ = cc.SendResponse(req.ID, nil, &RPCError{Code: "ERR_UNAUTHORIZED", Message: "invalid IPC token"})
				return
			}
			res, rpcErr := s.helloFn(params.ClientName)
			if rpcErr != nil {
				_ = cc.SendResponse(req.ID, nil, rpcErr)
				return
			}
			cc.authenticated = true
			cc.clientName = params.ClientName
			s.mu.Lock()
			s.clients[cc] = struct{}{}
			s.mu.Unlock()
			_ = cc.SendResponse(req.ID, res, nil)
			continue
		}

		handler, ok := s.handlers[req.Method]
		if !ok {
			_ = cc.SendResponse(req.ID, nil, &RPCError{Code: "ERR_METHOD_NOT_FOUND", Message: "unknown method: " + req.Method})
			continue
		}
		res, rpcErr := handler(cc, req.Params)
		_ = cc.SendResponse(req.ID, res, rpcErr)
	}
}
