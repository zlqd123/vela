package ssh

import (
	"errors"
	"io"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/termio"
)

// ErrSFTPTerminalUnsupported guards against attaching a terminal to an SFTP handle.
var ErrSFTPTerminalUnsupported = errors.New("ssh: SFTP-only sessions do not support terminal I/O")

// SFTPSession registers an SSH connection in the Hub without exposing a terminal.
// The underlying Session stays in the SSH manager for SFTP client lookup and sharing.
type SFTPSession struct {
	session *Session
	done    <-chan struct{}
}

var _ termio.Session = SFTPSession{}

// AsSFTP wraps s without starting a PTY, shell, or remote command. Repeated wraps
// share the same close notification. A nil session yields an unregistrable handle.
func AsSFTP(s *Session) SFTPSession {
	if s == nil {
		return SFTPSession{}
	}
	s.sftpOnce.Do(func() {
		s.sftpDone = make(chan struct{})
		var transportDone <-chan struct{}
		if s.transport != nil {
			transportDone = s.transport.done()
		}
		if transportDone == nil && s.stopOutput == nil {
			close(s.sftpDone)
			return
		}
		go func() {
			defer close(s.sftpDone)
			select {
			case <-s.stopOutput:
			case <-transportDone:
			}
			if s.manager != nil {
				s.manager.logger.Debug("SFTP-only SSH handle closed", zap.String("id", s.ID))
			}
		}()
	})
	return SFTPSession{session: s, done: s.sftpDone}
}

func (h SFTPSession) ID() string { return AsTermio(h.session).ID() }

func (h SFTPSession) Protocol() termio.Protocol { return termio.ProtocolSFTP }

func (h SFTPSession) Label() string { return AsTermio(h.session).Label() }

func (h SFTPSession) Stdin() io.WriteCloser { return nil }

func (h SFTPSession) Output() <-chan []byte { return nil }

func (h SFTPSession) Start(cols, rows int) error { return ErrSFTPTerminalUnsupported }

func (h SFTPSession) Resize(cols, rows int) error { return ErrSFTPTerminalUnsupported }

func (h SFTPSession) Close() error { return AsTermio(h.session).Close() }

// Done closes after this logical session closes or its SSH transport disconnects.
// A transport disconnect only notifies the owner; call Close to release the Hub's
// logical session and manager cache entries. Nil handles return nil.
func (h SFTPSession) Done() <-chan struct{} { return h.done }

// done waits once per cached connection, not once per logical SFTP session. The
// waiter lives exactly as long as the SSH transport; logical session watchers can
// exit on local close even while another tab still owns the shared connection.
func (h *hopClient) done() <-chan struct{} {
	h.waitOnce.Do(func() {
		h.waitDone = make(chan struct{})
		if h.target == nil {
			close(h.waitDone)
			return
		}
		go func() {
			_ = h.target.Wait()
			close(h.waitDone)
		}()
	})
	return h.waitDone
}
