// Package webdav implements the shared remote filesystem contract over HTTP(S).
package webdav

import (
	"errors"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ilaziness/vela/internal/remotefs"
)

const defaultTimeout = 30 * time.Second

// ValidateConfig checks an endpoint without making network requests. Credentials
// belong in Config, never in the URL; parsing errors deliberately omit the input.
func ValidateConfig(cfg remotefs.Config) error {
	_, err := parseConfig(cfg)
	return err
}

func parseConfig(cfg remotefs.Config) (*url.URL, error) {
	if cfg.Port < 0 || cfg.Port > 65535 {
		return nil, errors.New("webdav: port must be between 1 and 65535")
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("webdav: timeout must not be negative")
	}
	if strings.Contains(cfg.User, ":") || hasControl(cfg.User) {
		return nil, errors.New("webdav: invalid username")
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return nil, errors.New("webdav: host is required")
	}
	if !strings.Contains(host, "://") {
		host = "http://" + host
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, errors.New("webdav: invalid endpoint URL")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.Hostname() == "" {
		return nil, errors.New("webdav: endpoint must be an HTTP or HTTPS host")
	}
	if u.User != nil {
		return nil, errors.New("webdav: URL credentials are not allowed; use username and password fields")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return nil, errors.New("webdav: endpoint must not contain a query or fragment")
	}
	if hasControl(u.Host) || strings.Contains(u.Host, " ") || strings.ContainsRune(u.Host, '\\') || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("webdav: invalid endpoint host")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("webdav: invalid endpoint port")
		}
	} else if cfg.Port != 0 {
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(cfg.Port))
	}
	p, err := decodedURLPath(u)
	if err != nil {
		return nil, errors.New("webdav: invalid endpoint base path")
	}
	u.Path = strings.TrimSuffix(p, "/") + "/"
	u.RawPath = escapedPath(u.Path)
	return u, nil
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// decode each URL segment separately so an encoded separator cannot change the
// root boundary when hrefs and redirects are checked.
func decodedURLPath(u *url.URL) (string, error) {
	parts := strings.Split(u.EscapedPath(), "/")
	for i, part := range parts {
		p, err := url.PathUnescape(part)
		if err != nil || p == "." || p == ".." || strings.ContainsAny(p, "/\\") || hasControl(p) {
			return "", errors.New("webdav: invalid URL path")
		}
		parts[i] = p
	}
	return path.Clean("/" + strings.Join(parts, "/")), nil
}

func escapedPath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func virtualPath(name string) (string, error) {
	if strings.Contains(name, "\\") || hasControl(name) {
		return "", errors.New("webdav: invalid remote path")
	}
	var parts []string
	for _, p := range strings.Split(name, "/") {
		switch p {
		case "", ".":
		case "..":
			if len(parts) == 0 {
				return "", errors.New("webdav: path escapes the configured root")
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, p)
		}
	}
	return "/" + strings.Join(parts, "/"), nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
