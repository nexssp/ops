package project

import (
	"reflect"
	"testing"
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
