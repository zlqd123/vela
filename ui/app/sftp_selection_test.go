package app

import (
	"reflect"
	"testing"

	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/sftp"
)

func TestSFTPMultiSelection(t *testing.T) {
	s := newSFTPState("owner", "/local")
	s.RemoteDir = "/remote"
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		s.RemoteEntries = append(s.RemoteEntries, sftp.FileInfo{Name: name})
		s.LocalEntries = append(s.LocalEntries, localfs.Entry{Name: name, Path: "/local/" + name})
	}
	assert := func(want ...string) {
		t.Helper()
		if got := s.RemotePaths(); !reflect.DeepEqual(got, want) {
			t.Fatalf("remote selection = %v, want %v", got, want)
		}
	}
	s.ClickRemote("b", false, false)
	s.ClickRemote("d", true, false)
	assert("/remote/b", "/remote/d")
	// Shift extends from the last Ctrl click and can shrink again.
	s.ClickRemote("a", false, true)
	assert("/remote/a", "/remote/b", "/remote/c", "/remote/d")
	s.ClickRemote("c", false, true)
	assert("/remote/c", "/remote/d")
	// Ctrl+Shift adds a range to the existing selection.
	s.ClickRemote("a", true, false)
	s.ClickRemote("b", true, true)
	assert("/remote/a", "/remote/b", "/remote/c", "/remote/d")
	// Ctrl can remove the anchor without changing its range origin.
	s.ClickRemote("a", true, false)
	s.ClickRemote("c", false, true)
	assert("/remote/a", "/remote/b", "/remote/c")
	s.SelectAllRemote()
	assert("/remote/a", "/remote/b", "/remote/c", "/remote/d", "/remote/e")
	if !s.ActiveRemote {
		t.Fatal("remote click did not activate remote pane")
	}
	s.ClickLocal("/local/b", false, false)
	s.ClickLocal("/local/d", false, true)
	if want := []string{"/local/b", "/local/c", "/local/d"}; !reflect.DeepEqual(s.LocalPaths(), want) {
		t.Fatalf("local range = %v, want %v", s.LocalPaths(), want)
	}
	if s.ActiveRemote {
		t.Fatal("local click did not activate local pane")
	}
	s.SelectAllLocal()
	if len(s.LocalPaths()) != 5 {
		t.Fatalf("local select all = %v", s.LocalPaths())
	}
}

func TestClickSelectNilAndStaleAnchor(t *testing.T) {
	keys := []string{"a", "b", "c", "d"}
	var selected map[string]bool
	anchor := "removed"
	clickSelect(keys, &selected, &anchor, "b", true, true)
	if !reflect.DeepEqual(selected, map[string]bool{"b": true}) || anchor != "b" {
		t.Fatalf("first range with stale anchor: selection=%v anchor=%q", selected, anchor)
	}
	clickSelect(keys, &selected, &anchor, "d", false, true)
	if !reflect.DeepEqual(selected, map[string]bool{"b": true, "c": true, "d": true}) {
		t.Fatalf("continued range = %v", selected)
	}
	clickSelect(keys, &selected, &anchor, "missing", false, false)
	if anchor != "b" || len(selected) != 3 {
		t.Fatalf("missing row changed selection: %v, anchor=%q", selected, anchor)
	}
}

func TestSFTPPrunesRangeAnchor(t *testing.T) {
	s := newSFTPState("owner", "/local")
	s.RemoteEntries = []sftp.FileInfo{{Name: "a"}}
	s.LocalEntries = []localfs.Entry{{Path: "/local/a"}}
	s.RemoteAnchor, s.LocalAnchor = "gone", "/local/gone"
	s.RemoteSelected["gone"], s.LocalSelected["/local/gone"] = true, true
	s.PruneRemoteSelection()
	s.PruneLocalSelection()
	if s.RemoteAnchor != "" || s.LocalAnchor != "" || len(s.RemoteSelected)+len(s.LocalSelected) != 0 {
		t.Fatalf("stale selection was not pruned: %+v", s)
	}
}
