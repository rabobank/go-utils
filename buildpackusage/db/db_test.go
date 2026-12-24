package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenInsertListAndCount(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "buildpackusage.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}()

	records := []DropletBuildpack{
		{
			OrgName:          "org-a",
			SpaceName:        "space-a",
			AppName:          "app-a",
			DateCreated:      time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC),
			DateLastUpdated:  time.Date(2026, 9, 2, 11, 0, 0, 0, time.UTC),
			BuildpackName:    "java_buildpack",
			BuildpackVersion: "1.2.3",
			StackDroplet:     "cflinuxfs4",
			StackApp:         "cflinuxfs5",
		},
		{
			OrgName:          "org-b",
			SpaceName:        "space-b",
			AppName:          "app-b",
			DateCreated:      time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC),
			DateLastUpdated:  time.Date(2026, 9, 4, 13, 0, 0, 0, time.UTC),
			BuildpackName:    "nodejs_buildpack",
			BuildpackVersion: "4.5.6",
			StackDroplet:     "cflinuxfs5",
			StackApp:         "cflinuxfs4",
		},
	}

	if err := store.InsertMany(context.Background(), records); err != nil {
		t.Fatalf("InsertMany() error = %v", err)
	}

	count, err := store.Count(context.Background())
	if err != nil {
		t.Fatalf("Count() error = %v", err)
	}
	if count != int64(len(records)) {
		t.Fatalf("Count() = %d, want %d", count, len(records))
	}

	got, err := store.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(got) != len(records) {
		t.Fatalf("List() len = %d, want %d", len(got), len(records))
	}
	for i := range records {
		if got[i].OrgName != records[i].OrgName ||
			got[i].SpaceName != records[i].SpaceName ||
			got[i].AppName != records[i].AppName ||
			!got[i].DateCreated.Equal(records[i].DateCreated) ||
			!got[i].DateLastUpdated.Equal(records[i].DateLastUpdated) ||
			got[i].BuildpackName != records[i].BuildpackName ||
			got[i].BuildpackVersion != records[i].BuildpackVersion ||
			got[i].StackDroplet != records[i].StackDroplet ||
			got[i].StackApp != records[i].StackApp {
			t.Fatalf("List()[%d] = %+v, want %+v", i, got[i], records[i])
		}
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	valid := DropletBuildpack{
		OrgName:          "org",
		SpaceName:        "space",
		AppName:          "app",
		DateCreated:      time.Now().UTC(),
		DateLastUpdated:  time.Now().UTC(),
		BuildpackName:    "buildpack",
		BuildpackVersion: "1.0.0",
		StackDroplet:     "cflinuxfs4",
		StackApp:         "cflinuxfs5",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	if err := (DropletBuildpack{}).Validate(); err == nil {
		t.Fatal("Validate() error = nil, want error")
	}

	missingDropletStack := valid
	missingDropletStack.StackDroplet = ""
	if err := missingDropletStack.Validate(); err == nil {
		t.Fatal("Validate() with missing droplet stack = nil, want error")
	}

	missingAppStack := valid
	missingAppStack.StackApp = ""
	if err := missingAppStack.Validate(); err == nil {
		t.Fatal("Validate() with missing app stack = nil, want error")
	}
}
