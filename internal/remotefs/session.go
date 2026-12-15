package remotefs

import (
	"io"
	"sync"

	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/internal/utils"
)

// Session binds a file client to the application Hub without terminal requests.
type Session struct {
	id        string
	protocol  termio.Protocol
	label     string
	client    Client
	closeOnce sync.Once
	closeErr  error
}

func NewSession(p termio.Protocol, label string, client Client) *Session {
	return &Session{id: utils.GenerateRandomID(), protocol: p, label: label, client: client}
}
func (s *Session) ID() string                { return s.id }
func (s *Session) Protocol() termio.Protocol { return s.protocol }
func (s *Session) Label() string             { return s.label }
func (s *Session) Stdin() io.WriteCloser     { return nil }
func (s *Session) Output() <-chan []byte     { return nil }
func (s *Session) Start(int, int) error      { return ErrUnsupported }
func (s *Session) Resize(int, int) error     { return ErrUnsupported }
func (s *Session) RemoteFiles() Client       { return s.client }
func (s *Session) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.client.Close() })
	return s.closeErr
}
