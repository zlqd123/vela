package bookmark

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/internal/usererr"
)

func passwordFileProtocol(proto string) bool {
	return proto == string(termio.ProtocolFTP) || proto == string(termio.ProtocolWebDAV)
}

// PrepareFileEndpoint resolves a file bookmark's masked password through the Vault.
// It also validates unsaved editor drafts before they reach a connection backend.
func (s *Service) PrepareFileEndpoint(b Bookmark) (Bookmark, error) {
	if !passwordFileProtocol(b.Protocol) {
		return b, usererr.Coded("session.unknown_protocol", "Unknown session protocol: %s", b.Protocol)
	}
	if err := validateFileEndpoint(&b); err != nil {
		return b, err
	}
	if b.Password == PasswordMask {
		if b.ID == "" {
			return b, usererr.Coded("error.password_not_entered", "Password not entered")
		}
		stored, err := s.GetDecrypted(b.ID)
		if err != nil {
			return b, err
		}
		b.Password = stored.Password
	}
	return b, nil
}

func validateFileEndpoint(b *Bookmark) error {
	if err := ValidateProxy(*b); err != nil {
		return err
	}
	b.Host = strings.TrimSpace(b.Host)
	b.User = strings.TrimSpace(b.User)
	if b.Host == "" {
		return usererr.Coded("bookmark.host_required", "Host is required")
	}
	if b.Protocol == string(termio.ProtocolFTP) {
		if b.Port == 0 {
			b.Port = 21
		}
		if b.User == "" {
			return usererr.Coded("bookmark.user_required", "User is required")
		}
	} else {
		u, err := url.Parse(b.Host)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return usererr.Coded("bookmark.webdav_url_invalid", "Enter a valid HTTP or HTTPS WebDAV URL without embedded credentials")
		}
		if b.Port == 0 {
			b.Port = 80
			if u.Scheme == "https" {
				b.Port = 443
			}
		}
		// An explicit URL port is authoritative, matching the WebDAV backend.
		if u.Port() != "" {
			b.Port, err = strconv.Atoi(u.Port())
			if err != nil {
				return usererr.Coded("bookmark.port_required", "Port is required")
			}
		}
	}
	if b.Port < 1 || b.Port > 65535 {
		return usererr.Coded("bookmark.port_required", "Port is required")
	}
	b.PrivateKey = ""
	b.PrivateKeyPassword = ""
	b.SshKeyID = ""
	b.Certificate = ""
	b.ProxyJumpID = ""
	b.UseAgent = false
	b.ForwardAgent = false
	b.ProxyMode = "none"
	b.ProxyType = ""
	b.ProxyHost = ""
	b.ProxyPort = 0
	b.ProxyUser = ""
	b.ProxyPassword = ""
	b.SerialDevice = ""
	b.BaudRate = 0
	b.DataBits = 0
	b.Parity = ""
	b.StopBits = 0
	b.FlowControl = ""
	clearTerminalOptions(b)
	return nil
}
