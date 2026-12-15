package filesui

import (
	"context"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/ftp"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/internal/usererr"
	"github.com/ilaziness/vela/internal/webdav"
	"github.com/ilaziness/vela/ui/protocol"
)

// Connector authenticates a file client without allocating a terminal.
type Connector struct {
	mode termio.Protocol
	hub  *termio.Hub
	dial func(remotefs.Config) (remotefs.Client, error)
}

func (c *Connector) Protocol() termio.Protocol { return c.mode }

func (c *Connector) Connect(ctx context.Context, draft protocol.Draft) (termio.Session, error) {
	client, err := c.open(ctx, draft)
	if err != nil {
		return nil, err
	}
	p, _ := payloadFrom(draft.Payload)
	sess := remotefs.NewSession(c.mode, strings.TrimSpace(p.Host), client)
	// Cancellation owns only an in-flight connection. Once returned, the
	// application owns the session until disconnect, even if ctx later ends.
	stop := context.AfterFunc(ctx, func() { _ = sess.Close() })
	if !stop() || ctx.Err() != nil {
		_ = sess.Close()
		return nil, ctx.Err()
	}
	c.hub.Register(sess)
	applog.L().Debug("file connection authenticated", zap.String("protocol", string(c.mode)), zap.String("sessionID", sess.ID()))
	return sess, nil
}

func (c *Connector) Test(ctx context.Context, draft protocol.Draft) error {
	client, err := c.open(ctx, draft)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	err = client.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		applog.L().Warn("file connection test cleanup failed", zap.String("protocol", string(c.mode)), zap.Error(err))
		return usererr.New("files.connect_failed", "Could not connect to the file server. Check the address and credentials.")
	}
	return nil
}

func (c *Connector) open(ctx context.Context, draft protocol.Draft) (remotefs.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := configFromDraft(c.mode, draft)
	if err != nil {
		return nil, err
	}
	client, err := c.dial(cfg)
	if err != nil {
		applog.L().Warn("file connection failed", zap.String("protocol", string(c.mode)), zap.Error(err))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, usererr.New("files.connect_failed", "Could not connect to the file server. Check the address and credentials.")
	}
	if err := ctx.Err(); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func configFromDraft(mode termio.Protocol, draft protocol.Draft) (remotefs.Config, error) {
	p, ok := payloadFrom(draft.Payload)
	if !ok || draft.Protocol != mode || (mode == termio.ProtocolFTP && strings.TrimSpace(p.User) == "") {
		return remotefs.Config{}, usererr.New("files.invalid_config", "Check the file server address, port, and username.")
	}
	p = p.endpoint(mode)
	cfg := remotefs.Config{Host: p.Host, Port: p.Port, User: p.User, Password: p.Password, Timeout: 30 * time.Second}
	var err error
	switch mode {
	case termio.ProtocolFTP:
		err = ftp.ValidateConfig(cfg)
	case termio.ProtocolWebDAV:
		err = webdav.ValidateConfig(cfg)
	default:
		return remotefs.Config{}, usererr.New("files.invalid_config", "Check the file server address, port, and username.")
	}
	if err != nil {
		applog.L().Debug("file connection settings rejected", zap.String("protocol", string(mode)), zap.Error(err))
		return remotefs.Config{}, usererr.New("files.invalid_config", "Check the file server address, port, and username.")
	}
	return cfg, nil
}

func payloadFrom(v any) (Payload, bool) {
	switch p := v.(type) {
	case Payload:
		return p, true
	case *Payload:
		if p != nil {
			return *p, true
		}
	}
	return Payload{}, false
}

// Entry registers one basic file protocol with the shared form.
func Entry(p termio.Protocol, hub *termio.Hub) protocol.Entry {
	c := &Connector{mode: p, hub: hub}
	switch p {
	case termio.ProtocolFTP:
		c.dial = ftp.Dial
	case termio.ProtocolWebDAV:
		c.dial = webdav.Dial
	}
	return protocol.Entry{Protocol: p, Label: i18n.T("session.protocol." + string(p)), Enabled: c.dial != nil, Connect: c, Form: Form,
		NewDraft: func() protocol.Draft {
			payload := DefaultPayload(p)
			return protocol.Draft{Protocol: p, Payload: &payload}
		},
	}
}
