package bookmarks

import (
	"net/url"
	"strconv"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/ui/layout"
)

func passwordFileProtocol(proto string) bool { return proto == "ftp" || proto == "webdav" }
func fileProtocol(proto string) bool         { return proto == "sftp" || passwordFileProtocol(proto) }

func defaultFilePort(proto, host string) int {
	if proto == "ftp" {
		return 21
	}
	if u, err := url.Parse(host); err == nil {
		if port, err := strconv.Atoi(u.Port()); err == nil && port > 0 && port <= 65535 {
			return port
		}
		if u.Scheme == "https" {
			return 443
		}
	}
	return 80
}

// File bookmarks share address and password fields, but have no SSH transport.
func clearFileSSHOptions(b *bookmark.Bookmark) {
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
	b.StartupCmd = ""
	b.EnvVars = ""
	b.Term = ""
	b.Charset = ""
}

func fileConnFields(st *State) []gui.View {
	b := &st.Draft
	hostLabel, placeholder := i18n.T("bookmark.field.host"), i18n.T("bookmark.field.host_placeholder")
	if b.Protocol == "webdav" {
		hostLabel, placeholder = i18n.T("bookmark.field.webdav_url"), i18n.T("bookmark.field.webdav_url_placeholder")
	}
	port := ""
	if b.Port > 0 {
		port = strconv.Itoa(b.Port)
	}
	return []gui.View{
		formRow("bm-host", hostLabel+"*", b.Host, placeholder, false, func(v string) {
			previousDefault := defaultFilePort(b.Protocol, b.Host)
			b.Host = v
			if b.Port == 0 || b.Port == previousDefault {
				b.Port = defaultFilePort(b.Protocol, v)
			}
			st.Dirty = true
		}),
		formRow("bm-port", i18n.T("bookmark.field.port"), port,
			strconv.Itoa(defaultFilePort(b.Protocol, b.Host)), false, func(v string) {
				b.Port, _ = strconv.Atoi(v)
				st.Dirty = true
			}),
	}
}

func passwordField(st *State) gui.View {
	return formRow("bm-password", i18n.T("bookmark.field.password"),
		secretInputValue(st.Draft.Password),
		secretPlaceholder(st.HasPassword, i18n.T("bookmark.field.password_placeholder")), true, func(v string) {
			if applySecretInput(&st.Draft.Password, &st.HasPassword, v) {
				st.Dirty = true
			}
		})
}

func fileAuthBody(st *State) gui.View {
	label := i18n.T("bookmark.field.username")
	if st.Draft.Protocol == "ftp" {
		label += "*"
	}
	return gui.Column(layout.Flush(gui.ContainerCfg{
		Sizing: gui.FillFit, Spacing: gui.SpacingMedium,
		Content: []gui.View{
			formRow("bm-user", label, st.Draft.User, i18n.T("bookmark.field.username_placeholder"), false, func(v string) {
				st.Draft.User = v
				st.Dirty = true
			}),
			passwordField(st),
		},
	}))
}
