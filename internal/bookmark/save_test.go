package bookmark

import (
	"testing"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/database"
)

func TestSaveFirstBookmarkCreatesDefaultGroup(t *testing.T) {
	db := database.NewDatabase(t.TempDir(), zap.NewNop())
	if err := db.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(zap.NewNop(), db, nil, nil, nil, nil, nil)
	id, err := svc.Save(Bookmark{Title: "first", Protocol: "ssh", Host: "example.invalid", Port: 22, User: "test-user"})
	if err != nil {
		t.Fatalf("first bookmark save failed: %v", err)
	}
	if id == "" {
		t.Fatal("saved bookmark has no id")
	}
	group, err := db.BookmarkRepo.GetGroupByName(DefaultGroupName)
	if err != nil || group == nil {
		t.Fatalf("default group was not persisted: %v", err)
	}
}

func TestSaveDoesNotCreateMissingCustomGroup(t *testing.T) {
	db := database.NewDatabase(t.TempDir(), zap.NewNop())
	if err := db.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(zap.NewNop(), db, nil, nil, nil, nil, nil)
	_, err := svc.Save(Bookmark{GroupName: "missing-custom", Title: "first", Protocol: "ssh", Host: "example.invalid", Port: 22, User: "test-user"})
	if err == nil {
		t.Fatal("missing custom group must fail")
	}
	groups, err := db.BookmarkRepo.GetAllGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Fatal("failed save created unexpected groups")
	}
}
