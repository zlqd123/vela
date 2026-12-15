package sshui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/ssh"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
)

// Connector dials SSH or SFTP via the shared SSH engine.
type Connector struct {
	mgr         *ssh.Manager
	hub         *termio.Hub
	logger      *zap.Logger
	globalProxy func() ssh.GlobalProxy
	mode        termio.Protocol
}

// NewConnector wires mgr and hub.
func NewConnector(mgr *ssh.Manager, hub *termio.Hub, logger *zap.Logger, globalProxy func() ssh.GlobalProxy) *Connector {
	if logger == nil {
		logger = zap.NewNop()
	}
	if globalProxy == nil {
		globalProxy = func() ssh.GlobalProxy { return ssh.GlobalProxy{} }
	}
	return &Connector{mgr: mgr, hub: hub, logger: logger, globalProxy: globalProxy, mode: termio.ProtocolSSH}
}

// NewSFTPConnector authenticates through SSH without starting a terminal.
func NewSFTPConnector(mgr *ssh.Manager, hub *termio.Hub, logger *zap.Logger, globalProxy func() ssh.GlobalProxy) *Connector {
	c := NewConnector(mgr, hub, logger, globalProxy)
	c.mode = termio.ProtocolSFTP
	return c
}

// Protocol implements protocol.Connector.
func (c *Connector) Protocol() termio.Protocol {
	if c.mode == termio.ProtocolSFTP {
		return termio.ProtocolSFTP
	}
	return termio.ProtocolSSH
}

// Connect dials and registers the session on the hub.
func (c *Connector) Connect(_ context.Context, draft protocol.Draft) (termio.Session, error) {
	ep, err := endpointFromDraft(draft)
	if err != nil {
		return nil, err
	}
	proxy, err := ssh.ResolveDialProxy("inherit", ssh.ProxyConfig{}, c.globalProxy())
	if err != nil {
		return nil, ssh.MapUserError(err)
	}
	id, err := c.mgr.Connect([]ssh.Endpoint{ep}, proxy)
	if err != nil {
		return nil, ssh.MapUserError(err)
	}
	sess, err := c.mgr.GetSession(id)
	if err != nil {
		_ = c.mgr.CloseSession(id)
		return nil, ssh.MapUserError(err)
	}
	var hs termio.Session = ssh.AsTermio(sess)
	if c.Protocol() == termio.ProtocolSFTP {
		hs = ssh.AsSFTP(sess)
	}
	c.logger.Debug("connection authenticated", zap.String("protocol", string(c.Protocol())), zap.String("sessionID", id))
	c.hub.Register(hs)
	return hs, nil
}

// Test dials without keeping a session.
func (c *Connector) Test(_ context.Context, draft protocol.Draft) error {
	ep, err := endpointFromDraft(draft)
	if err != nil {
		return err
	}
	proxy, err := ssh.ResolveDialProxy("inherit", ssh.ProxyConfig{}, c.globalProxy())
	if err != nil {
		return ssh.MapUserError(err)
	}
	if c.Protocol() != termio.ProtocolSFTP {
		return ssh.MapUserError(c.mgr.TestConnect([]ssh.Endpoint{ep}, proxy, ""))
	}

	// Verify the subsystem on a temporary connection; SSH authentication
	// alone can succeed when the server disables SFTP.
	return ssh.MapUserError(c.mgr.TestSFTP([]ssh.Endpoint{ep}, proxy, ""))
}

func endpointFromDraft(draft protocol.Draft) (ssh.Endpoint, error) {
	p, ok := payloadFrom(draft.Payload)
	if !ok {
		return ssh.Endpoint{}, fmt.Errorf("invalid SSH draft payload")
	}
	host := strings.TrimSpace(p.Host)
	user := strings.TrimSpace(p.User)
	if host == "" || user == "" {
		return ssh.Endpoint{}, errors.New(i18n.T("bookmark.connect_fields_required"))
	}
	port := p.Port
	if port <= 0 {
		port = 22
	}
	ep := ssh.Endpoint{
		Host:        host,
		Port:        port,
		User:        user,
		Password:    p.Password,
		KeyPassword: p.KeyPassword,
	}
	if path := strings.TrimSpace(p.KeyPath); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return ssh.Endpoint{}, fmt.Errorf("read key file: %w", err)
		}
		ep.KeyPEM = string(b)
		ep.Key = path
	}
	if path := strings.TrimSpace(p.CertPath); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return ssh.Endpoint{}, fmt.Errorf("read certificate: %w", err)
		}
		ep.Certificate = string(b)
	}
	return ep, nil
}

func payloadFrom(v any) (Payload, bool) {
	switch p := v.(type) {
	case Payload:
		return p, true
	case *Payload:
		if p == nil {
			return Payload{}, false
		}
		return *p, true
	default:
		return Payload{}, false
	}
}

// Entry builds the registry entry for SSH.
func Entry(mgr *ssh.Manager, hub *termio.Hub, logger *zap.Logger, globalProxy func() ssh.GlobalProxy) protocol.Entry {
	return connectionEntry(NewConnector(mgr, hub, logger, globalProxy), "session.protocol.ssh")
}

// SFTPEntry reuses the SSH credentials form for file-only connections.
func SFTPEntry(mgr *ssh.Manager, hub *termio.Hub, logger *zap.Logger, globalProxy func() ssh.GlobalProxy) protocol.Entry {
	return connectionEntry(NewSFTPConnector(mgr, hub, logger, globalProxy), "session.protocol.sftp")
}

func connectionEntry(c *Connector, labelKey string) protocol.Entry {
	mode := c.Protocol()
	return protocol.Entry{
		Protocol: mode,
		Label:    i18n.T(labelKey),
		Enabled:  true,
		Connect:  c,
		Form:     Form,
		NewDraft: func() protocol.Draft {
			p := DefaultPayload()
			return protocol.Draft{Protocol: mode, Payload: &p}
		},
	}
}
