package app

import (
	"reflect"
	"testing"

	"github.com/go-gui-org/go-gui/gui"
)

func TestSFTPClipboardTracksSourceAndSessionAndCopiesPathSlice(t *testing.T) {
	a, b := newSFTPState("a", "/local"), newSFTPState("b", "/other")
	state := &State{SFTP: map[string]*SFTPState{"a": a, "b": b}}
	w := gui.NewTestWindow(t, gui.WindowCfg{Width: 600, Height: 400, State: state})
	ctrl := &Controller{}
	paths := []string{"/local/中文.txt", "/local/folder"}
	ctrl.SFTPCopyLocal(w, "a", paths)
	paths[0] = "changed"
	if !a.HasClipboard() || a.ClipRemote || a.ClipOp != clipCopy || a.ClipSeq != 1 || a.ClipPaths[0] != "/local/中文.txt" {
		t.Fatalf("local clipboard=%+v", a)
	}
	if b.HasClipboard() {
		t.Fatal("clipboard leaked into another session")
	}
	ctrl.SFTPCutRemote(w, "a", []string{"/remote/one", "/remote/two"})
	if !a.ClipRemote || a.ClipOp != clipCut || a.ClipSeq != 2 || !reflect.DeepEqual(a.ClipPaths, []string{"/remote/one", "/remote/two"}) {
		t.Fatalf("remote cut=%+v", a)
	}
	ctrl.SFTPCopyRemote(w, "b", []string{"/remote/other"})
	if !b.ClipRemote || a.ClipOp != clipCut {
		t.Fatal("session clipboard overwritten")
	}
}
