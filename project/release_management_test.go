package project

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestReleaseCleanupCandidatesProtectPointersAndRetainNewestInactive(t *testing.T) {
	releases := []ReleaseRecord{
		{ID: "20261212T180000Z-abcdefgh", Active: true},
		{ID: "20261212T170000Z-abcdefgh", Previous: true},
		{ID: "20261212T160000Z-abcdefgh"},
		{ID: "20261212T150000Z-abcdefgh"},
		{ID: "20261212T140000Z-abcdefgh"},
		{ID: "20261212T130000Z-abcdefgh"},
		{ID: "20261212T120000Z-abcdefgh"},
	}
	got := releaseCleanupCandidates(releases, 3)
	want := []string{"20261212T130000Z-abcdefgh", "20261212T120000Z-abcdefgh"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("releaseCleanupCandidates() = %v, want %v", got, want)
	}
}

func TestReleaseCleanupCandidatesUseModificationTimeForCommitIDs(t *testing.T) {
	releases := []ReleaseRecord{
		{ID: "ffffffffffffffffffffffffffffffffffffffff", ModifiedAtUnix: 10},
		{ID: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", ModifiedAtUnix: 20},
		{ID: "dddddddddddddddddddddddddddddddddddddddd", ModifiedAtUnix: 30},
		{ID: "0000000000000000000000000000000000000000", ModifiedAtUnix: 40},
	}
	got := releaseCleanupCandidates(releases, 3)
	want := []string{"ffffffffffffffffffffffffffffffffffffffff"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("releaseCleanupCandidates() = %v, want %v", got, want)
	}
}

func TestListReleasesReturnsModificationTimeForCommitIDs(t *testing.T) {
	root := t.TempDir()
	releasesDir := filepath.Join(root, "releases")
	if err := os.Mkdir(releasesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const olderID = "ffffffffffffffffffffffffffffffffffffffff"
	const newerID = "0000000000000000000000000000000000000000"
	for id, modified := range map[string]int64{olderID: 10, newerID: 20} {
		directory := filepath.Join(releasesDir, id)
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		instant := time.Unix(modified, 0)
		if err := os.Chtimes(directory, instant, instant); err != nil {
			t.Fatal(err)
		}
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	records, err := driver.ListReleases(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root)
	if err != nil {
		t.Fatalf("ListReleases() error = %v", err)
	}
	if len(records) != 2 || records[0].ID != newerID || records[0].ModifiedAtUnix != 20 || records[1].ID != olderID || records[1].ModifiedAtUnix != 10 {
		t.Fatalf("ListReleases() = %+v, want newest commit ID first with remote timestamps", records)
	}
}

func TestReleasePointerIDRejectsNonOPSOrOutOfRootPaths(t *testing.T) {
	root := "/srv/apps/sample"
	id := "20261212T180000Z-abcdefgh"
	got, err := releasePointerID(root, root+"/releases/"+id)
	if err != nil || got != id {
		t.Fatalf("releasePointerID(valid) = %q, %v; want %q, nil", got, err, id)
	}
	for _, pointer := range []string{
		"/srv/apps/other/releases/" + id,
		root + "/releases/../current",
		root + "/releases/not-an-ops-release",
		"relative/releases/" + id,
	} {
		if _, err := releasePointerID(root, pointer); err == nil {
			t.Errorf("releasePointerID(%q) accepted an unsafe pointer", pointer)
		}
	}
}
