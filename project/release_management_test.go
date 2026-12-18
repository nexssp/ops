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

func TestReleaseCleanupCandidatesNeverIncludesThreeNewestReleases(t *testing.T) {
	releases := []ReleaseRecord{
		{ID: "20261212T120000Z-aaaaaaaa", ModifiedAtUnix: 10, Active: true},
		{ID: "20261212T130000Z-bbbbbbbb", ModifiedAtUnix: 20, Previous: true},
		{ID: "20261212T140000Z-cccccccc", ModifiedAtUnix: 30},
		{ID: "20261212T150000Z-dddddddd", ModifiedAtUnix: 40},
		{ID: "20261212T160000Z-eeeeeeee", ModifiedAtUnix: 50},
		{ID: "20261212T170000Z-ffffffff", ModifiedAtUnix: 60},
	}
	candidates := releaseCleanupCandidates(releases, 3)
	protected := map[string]bool{
		"20261212T150000Z-dddddddd": true,
		"20261212T160000Z-eeeeeeee": true,
		"20261212T170000Z-ffffffff": true,
	}
	for _, candidate := range candidates {
		if protected[candidate] {
			t.Errorf("releaseCleanupCandidates() included one of the three newest releases: %s", candidate)
		}
	}
}

func TestCleanupReleasesRefusesNewestReleaseEvenWhenPassedDirectly(t *testing.T) {
	root := t.TempDir()
	releasesDir := filepath.Join(root, "releases")
	if err := os.Mkdir(releasesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ids := []string{
		"20261212T140000Z-cccccccc",
		"20261212T150000Z-dddddddd",
		"20261212T160000Z-eeeeeeee",
		"20261212T170000Z-ffffffff",
		"20261212T180000Z-aaaaaaaa",
		"20261212T190000Z-bbbbbbbb",
	}
	for index, id := range ids {
		directory := filepath.Join(releasesDir, id)
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		instant := time.Unix(int64(index+1), 0)
		if err := os.Chtimes(directory, instant, instant); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("releases", ids[0]), filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("releases", ids[1]), filepath.Join(root, "previous")); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	sshConfig := VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}
	err := driver.CleanupReleases(context.Background(), sshConfig, root, []string{ids[5]})
	if err == nil {
		t.Fatal("CleanupReleases() removed a release in the protected newest three")
	}
	if err := driver.CleanupReleases(context.Background(), sshConfig, root, []string{ids[0]}); err == nil {
		t.Fatal("CleanupReleases() removed the relative current release pointer target")
	}
	if err := driver.CleanupReleases(context.Background(), sshConfig, root, []string{ids[1]}); err == nil {
		t.Fatal("CleanupReleases() removed the relative previous release pointer target")
	}
	if err := driver.CleanupReleases(context.Background(), sshConfig, root, []string{ids[2]}); err != nil {
		t.Fatalf("CleanupReleases() rejected an eligible release with relative pointers present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(releasesDir, ids[2])); !os.IsNotExist(err) {
		t.Fatalf("eligible older release still exists or stat failed unexpectedly: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := driver.CleanupReleases(context.Background(), sshConfig, root, []string{ids[0]}); err != nil {
		t.Fatalf("CleanupReleases() rejected the oldest eligible release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(releasesDir, ids[0])); !os.IsNotExist(err) {
		t.Fatalf("eligible older release still exists or stat failed unexpectedly: %v", err)
	}
	for _, id := range ids[3:] {
		if _, err := os.Stat(filepath.Join(releasesDir, id)); err != nil {
			t.Errorf("one of the three newest releases %q was removed: %v", id, err)
		}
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

func TestListReleasesIgnoresLegacyCurrentRootAndResolvesRelativePrevious(t *testing.T) {
	root := t.TempDir()
	const (
		currentID = "20261218T230000Z-12345678"
		legacyID  = "20261218T211140Z-5d5e51df"
	)
	if err := os.MkdirAll(filepath.Join(root, "releases", currentID), 0o700); err != nil {
		t.Fatal(err)
	}
	legacyRoot := t.TempDir()
	legacyRelease := filepath.Join(legacyRoot, "releases", legacyID)
	if err := os.MkdirAll(legacyRelease, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(legacyRelease, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("releases", currentID), filepath.Join(root, "previous")); err != nil {
		t.Fatal(err)
	}

	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	records, err := driver.ListReleases(context.Background(), VPSSSHConfig{Host: "localhost", User: "tester", Port: 22}, root)
	if err != nil {
		t.Fatalf("ListReleases() error = %v", err)
	}
	if len(records) != 1 || records[0].ID != currentID || records[0].Active || !records[0].Previous {
		t.Fatalf("ListReleases() = %+v, want one unmanaged-current release marked previous", records)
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
		root + "/releases/../current",
		root + "/releases/not-an-ops-release",
		"relative/releases/" + id,
		"/srv/apps/other/current",
		"/srv/apps/other/releases/not-an-ops-release",
	} {
		if _, err := releasePointerID(root, pointer); err == nil {
			t.Errorf("releasePointerID(%q) accepted an unsafe pointer", pointer)
		}
	}
	if got, err := releasePointerID(root, "/srv/apps/previous/releases/"+id); err != nil || got != "" {
		t.Fatalf("releasePointerID(legacy root) = %q, %v; want unmanaged empty ID, nil", got, err)
	}
}
