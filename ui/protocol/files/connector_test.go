package filesui

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/internal/usererr"
	"github.com/ilaziness/vela/ui/protocol"
)

type lifecycleClient struct {
	remotefs.Client
	closed atomic.Int32
}

func (c *lifecycleClient) Close() error { c.closed.Add(1); return nil }

func TestFileConnectorOwnsSessionAndTestCleanup(t *testing.T) {
	for _, mode := range []termio.Protocol{termio.ProtocolFTP, termio.ProtocolWebDAV} {
		t.Run(string(mode), func(t *testing.T) {
			hub := termio.NewHub()
			client := &lifecycleClient{}
			c := &Connector{mode: mode, hub: hub, dial: func(remotefs.Config) (remotefs.Client, error) { return client, nil }}
			p := DefaultPayload(mode)
			p.Host, p.User = "files.example.test", "alice"
			d := protocol.Draft{Protocol: mode, Payload: &p}
			ctx, cancel := context.WithCancel(context.Background())
			s, err := c.Connect(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			if s.Protocol() != mode || s.Stdin() != nil || s.Output() != nil || s.(*remotefs.Session).RemoteFiles() != client {
				t.Fatal("file session requested a terminal or lost its client")
			}
			if _, ok := hub.Get(s.ID()); !ok || client.closed.Load() != 0 {
				t.Fatal("successful session was closed or not registered")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			if client.closed.Load() != 1 {
				t.Fatal("file session close is not idempotent")
			}
			client = &lifecycleClient{}
			if err := c.Test(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			if client.closed.Load() != 1 || len(hub.Active()) != 1 {
				t.Fatal("connection test retained a client or registered a session")
			}
			client = &lifecycleClient{}
			ctx, cancel = context.WithCancel(context.Background())
			c.dial = func(remotefs.Config) (remotefs.Client, error) { cancel(); return client, nil }
			if _, err := c.Connect(ctx, d); !errors.Is(err, context.Canceled) || client.closed.Load() != 1 {
				t.Fatal("canceled dial retained a client")
			}
		})
	}
}

func TestFileDraftValidationAndURLDefaults(t *testing.T) {
	for _, tc := range []struct {
		mode     termio.Protocol
		host     string
		port     int
		user     string
		wantPort int
		valid    bool
	}{
		{termio.ProtocolFTP, "files.example.test", 21, "alice", 21, true},
		{termio.ProtocolFTP, "files.example.test", 21, "", 0, false},
		{termio.ProtocolWebDAV, "https://files.example.test/dav/", 80, "", 0, true},
		{termio.ProtocolWebDAV, "https://files.example.test:8443/dav/", 80, "alice", 0, true},
		{termio.ProtocolWebDAV, "files.example.test", 8080, "alice", 8080, true},
		{termio.ProtocolWebDAV, "https://alice:secret@files.example.test/", 80, "", 0, false},
	} {
		p := Payload{Host: tc.host, Port: tc.port, User: tc.user}
		cfg, err := configFromDraft(tc.mode, protocol.Draft{Protocol: tc.mode, Payload: &p})
		if tc.valid {
			if err != nil || cfg.Port != tc.wantPort {
				t.Fatalf("%s port defaults failed: %v, port=%d", tc.mode, err, cfg.Port)
			}
		} else {
			if ue, ok := usererr.As(err); !ok || ue.Code != "files.invalid_config" {
				t.Fatal("invalid settings lack a user-facing error")
			}
		}
	}
}
