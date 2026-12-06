package fonts

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
	"github.com/go-gui-org/go-gui/gui/backend/soft"

	"github.com/ilaziness/vela/internal/config"
)

func TestApplyScalesSFTPTextRolesHeadless(t *testing.T) {
	previousTheme := gui.CurrentTheme()
	t.Cleanup(func() { gui.SetTheme(previousTheme) })

	type metric struct {
		fontSize float32
		height   float32
	}
	roleNames := []string{
		"default", "secondary", "label", "disabled", "placeholder",
		"display", "title", "title-small", "body-large", "body", "body-small",
		"caption", "caption-small", "code", "code-small", "code-tiny",
		"icon-xlarge", "icon-large", "icon-medium", "icon-small", "icon-xsmall", "icon-tiny",
		"error", "success", "warning", "link",
	}
	measured := make(map[string]map[int]metric)
	for _, fontSize := range []int{14, 18} {
		cfg := config.Default()
		cfg.General.Theme = "dark"
		cfg.General.FontSize = fontSize
		Apply(cfg)
		th := gui.CurrentTheme()

		roles := []struct {
			name  string
			style gui.TextStyle
			text  string
		}{
			{name: "default", style: th.TextStyleDef},
			{name: "secondary", style: th.TextStyleSecondary},
			{name: "label", style: th.TextStyleLabel},
			{name: "disabled", style: th.TextStyleDisabled},
			{name: "placeholder", style: th.TextStylePlaceholder},
			{name: "display", style: th.TextStyleDisplay},
			{name: "title", style: th.TextStyleTitle},
			{name: "title-small", style: th.TextStyleTitleSmall},
			{name: "body-large", style: th.TextStyleBodyLarge},
			{name: "body", style: th.TextStyleBody},
			{name: "body-small", style: th.TextStyleBodySmall},
			{name: "caption", style: th.TextStyleCaption},
			{name: "caption-small", style: th.TextStyleCaptionSmall},
			{name: "code", style: th.TextStyleCode},
			{name: "code-small", style: th.TextStyleCodeSmall},
			{name: "code-tiny", style: th.TextStyleCodeTiny},
			{name: "icon-xlarge", style: th.TextStyleIconXLarge, text: gui.IconFile},
			{name: "icon-large", style: th.TextStyleIconLarge, text: gui.IconFile},
			{name: "icon-medium", style: th.TextStyleIconMedium, text: gui.IconFile},
			{name: "icon-small", style: th.TextStyleIconSmall, text: gui.IconFile},
			{name: "icon-xsmall", style: th.TextStyleIconXSmall, text: gui.IconFile},
			{name: "icon-tiny", style: th.TextStyleIconTiny, text: gui.IconFile},
			{name: "error", style: th.TextStyleError},
			{name: "success", style: th.TextStyleSuccess},
			{name: "warning", style: th.TextStyleWarning},
			{name: "link", style: th.TextStyleLink},
		}
		views := make([]gui.View, 0, len(roles))
		for _, role := range roles {
			text := role.text
			if text == "" {
				text = "SFTP file row"
			}
			views = append(views, gui.Text(gui.TextCfg{
				ID:        "font-role-" + role.name,
				Text:      text,
				TextStyle: role.style,
				Sizing:    gui.FitFit,
			}))
		}
		win := gui.NewTestWindow(t, gui.WindowCfg{
			Width: 460, Height: 900,
			OnInit: func(w *gui.Window) {
				w.SetView(func(*gui.Window) gui.View {
					return gui.Column(gui.ContainerCfg{ID: "font-role-test", Sizing: gui.FitFit, Content: views})
				})
			},
		})
		png := filepath.Join(t.TempDir(), fmt.Sprintf("font-roles-%d.png", fontSize))
		if err := soft.RenderToPNG(win, 2, png); err != nil {
			t.Fatal(err)
		}
		root := win.TestRender(nil)
		for _, role := range roles {
			id := "font-role-" + role.name
			layout := findFontRoleLayout(root, id)
			if layout == nil || layout.Shape == nil {
				t.Fatalf("rendered layout missing %q", id)
			}
			if measured[role.name] == nil {
				measured[role.name] = make(map[int]metric)
			}
			measured[role.name][fontSize] = metric{fontSize: role.style.Size, height: layout.Shape.Height}
		}
	}

	for _, role := range roleNames {
		small, large := measured[role][14], measured[role][18]
		t.Logf("%s: general.font_size 14→18; role size %.1f→%.1f, rendered height %.1f→%.1f",
			role, small.fontSize, large.fontSize, small.height, large.height)
		if large.fontSize <= small.fontSize {
			t.Errorf("%s role size did not grow: %.1f → %.1f", role, small.fontSize, large.fontSize)
		}
		if large.height <= small.height {
			t.Errorf("%s rendered height did not grow: %.1f → %.1f", role, small.height, large.height)
		}
	}
}

func findFontRoleLayout(layout *gui.Layout, id string) *gui.Layout {
	if layout == nil || layout.Shape == nil {
		return nil
	}
	if layout.Shape.ID == id {
		return layout
	}
	for i := range layout.Children {
		if found := findFontRoleLayout(&layout.Children[i], id); found != nil {
			return found
		}
	}
	return nil
}
