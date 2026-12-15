package filesui

import (
	"strconv"

	"github.com/go-gui-org/go-gui/gui"

	"github.com/ilaziness/vela/internal/bookmark"
	"github.com/ilaziness/vela/internal/i18n"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/layout"
	"github.com/ilaziness/vela/ui/protocol"
)

// Form renders only the credentials supported by FTP and WebDAV.
func Form(bus protocol.Bus, draft *protocol.Draft) gui.View {
	p := ensurePayload(draft)
	th := gui.CurrentTheme()
	busy, busyOp := bus.Busy()
	hostLabel, placeholder := i18n.T("bookmark.field.host"), i18n.T("bookmark.field.host_placeholder")
	if draft.Protocol == termio.ProtocolWebDAV {
		hostLabel, placeholder = i18n.T("bookmark.field.webdav_url"), i18n.T("bookmark.field.webdav_url_placeholder")
	}
	userLabel := i18n.T("bookmark.field.username")
	if draft.Protocol == termio.ProtocolFTP {
		userLabel += "*"
	}
	field := func(id, label, value, hint string, password bool, change func(string)) gui.View {
		return gui.Input(gui.InputCfg{ID: id, Label: label, Text: value, Placeholder: hint, IsPassword: password, Sizing: gui.FillFit, Disabled: busy,
			OnTextChanged: func(v string, ctx gui.EventCtx) { change(v); ctx.Consume() },
		})
	}
	return gui.Column(layout.Flush(gui.ContainerCfg{Sizing: gui.FillFit, Spacing: gui.SpacingMedium, HAlign: gui.HAlignStart, Content: []gui.View{
		field("files-host", hostLabel+"*", p.Host, placeholder, false, func(v string) { p.Host = v }),
		field("files-port", i18n.T("bookmark.field.port")+"*", strconv.Itoa(p.Port), "", false, func(v string) {
			n, err := strconv.Atoi(v)
			if err == nil {
				p.Port = n
			}
		}),
		field("files-user", userLabel, p.User, "", false, func(v string) { p.User = v }),
		field("files-pass", i18n.T("bookmark.field.password"), p.Password, "", true, func(v string) { p.Password = v }),
		gui.Row(layout.Flush(gui.ContainerCfg{Sizing: gui.FillFit, Spacing: gui.SpacingMedium, HAlign: gui.HAlignCenter, Content: []gui.View{
			protocol.FormActionBtn(th, "files-test", i18n.T("bookmark.test_connect"), i18n.T("shell.action.testing"), "test", gui.ButtonSecondary, busy, busyOp, func(ctx gui.EventCtx) { ctx.Consume(); bus.Test(*draft) }),
			protocol.FormActionBtn(th, "files-connect", i18n.T("common.connect"), i18n.T("shell.action.connecting"), "connect", gui.ButtonPrimary, busy, busyOp, func(ctx gui.EventCtx) { ctx.Consume(); bus.Connect(*draft) }),
			gui.Button(gui.ButtonCfg{ID: "files-save", Label: i18n.T("common.save"), Variant: gui.ButtonGhost, Disabled: busy, OnClick: func(ctx gui.EventCtx) {
				ctx.Consume()
				endpoint := p.endpoint(draft.Protocol)
				bus.SaveBookmark(bookmark.Bookmark{Protocol: string(draft.Protocol), Host: endpoint.Host, Port: endpoint.Port, User: endpoint.User, Password: endpoint.Password, ProxyMode: "none"})
			}}),
		}})),
	}}))
}

func ensurePayload(draft *protocol.Draft) *Payload {
	if p, ok := draft.Payload.(*Payload); ok && p != nil {
		return p
	}
	p, ok := payloadFrom(draft.Payload)
	if !ok {
		p = DefaultPayload(draft.Protocol)
	}
	draft.Payload = &p
	return &p
}
