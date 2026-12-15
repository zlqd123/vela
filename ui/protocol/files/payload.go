// Package filesui provides the shared FTP and WebDAV connection UI.
package filesui

import (
	"strings"

	"github.com/ilaziness/vela/internal/termio"
)

// Payload is the basic file-server form snapshot; Host accepts a WebDAV URL.
type Payload struct {
	Host     string
	Port     int
	User     string
	Password string
}

func DefaultPayload(p termio.Protocol) Payload {
	port := 80
	if p == termio.ProtocolFTP {
		port = 21
	}
	return Payload{Port: port}
}

// endpoint keeps quick Connect/Test and bookmark Save on the same address.
// A complete URL supplies its scheme default or explicit URL port; a bare
// host and non-default form ports continue to use the entered port.
func (p Payload) endpoint(mode termio.Protocol) Payload {
	p.Host = strings.TrimSpace(p.Host)
	p.User = strings.TrimSpace(p.User)
	if mode == termio.ProtocolWebDAV && strings.Contains(p.Host, "://") && p.Port == 80 {
		p.Port = 0
	}
	return p
}
