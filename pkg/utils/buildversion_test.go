package utils

import (
	"strings"
	"testing"
	"time"
)

func setBuildVersionOverrides(t *testing.T, head, tags, branch, date string) {
	t.Helper()
	oldHEAD, oldTags, oldBranch, oldDate := BuildHEAD, BuildTags, BuildBranch, BuildDate
	t.Cleanup(func() {
		BuildHEAD, BuildTags, BuildBranch, BuildDate = oldHEAD, oldTags, oldBranch, oldDate
	})
	BuildHEAD, BuildTags, BuildBranch, BuildDate = head, tags, branch, date
}

func TestNewBuildVersionKeepsEmbeddedMetadataWithoutOverrides(t *testing.T) {
	setBuildVersionOverrides(t, "", "", "", "")
	raw := []byte("HEAD: embedded\ntags: v0.4.0\nbranch: master\n")
	version, err := NewBuildVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	if version.HEAD == nil || *version.HEAD != "embedded" || len(version.Tags) != 1 || version.Tags[0] != "v0.4.0" {
		t.Fatalf("embedded version = %+v", version)
	}
	if string(version.Raw()) != string(raw) {
		t.Fatalf("raw metadata changed without overrides: %q", version.Raw())
	}
}

func TestNewBuildVersionOverridesStructAndRawMetadata(t *testing.T) {
	setBuildVersionOverrides(t, "injected-head", "v0.5.0 v0.5.0-rc", "injected-branch", "2026-12-15T14:00:00Z")
	version, err := NewBuildVersion([]byte("HEAD: embedded\ntags: v0.4.0\nbranch: master\nbuildDate: 2020-01-01T00:00:00Z\n"))
	if err != nil {
		t.Fatal(err)
	}
	if version.HEAD == nil || *version.HEAD != "injected-head" || version.Branch == nil || *version.Branch != "injected-branch" {
		t.Fatalf("injected version = %+v", version)
	}
	if len(version.Tags) != 2 || version.Tags[0] != "v0.5.0" || version.Tags[1] != "v0.5.0-rc" {
		t.Fatalf("injected tags = %v", version.Tags)
	}
	if version.BuildDate == nil || !version.BuildDate.Equal(time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("injected date = %v", version.BuildDate)
	}
	raw := string(version.Raw())
	for _, expected := range []string{"HEAD: injected-head\n", "tags: v0.5.0 v0.5.0-rc\n", "branch: injected-branch\n", "buildDate: 2026-12-15T14:00:00Z\n"} {
		if !strings.Contains(raw, expected) {
			t.Errorf("effective raw metadata missing %q: %q", expected, raw)
		}
	}
	if strings.Contains(raw, "embedded") || strings.Contains(raw, "v0.4.0") {
		t.Fatalf("effective raw metadata retains overridden values: %q", raw)
	}
}

func TestNewBuildVersionAcceptsOnlyInjectedTagsWithoutVersionFile(t *testing.T) {
	setBuildVersionOverrides(t, "", "v0.5.0", "", "")
	version, err := NewBuildVersion(nil)
	if err != nil {
		t.Fatal(err)
	}
	if version.HEAD != nil || len(version.Tags) != 1 || version.Tags[0] != "v0.5.0" {
		t.Fatalf("injected-only version = %+v", version)
	}
	if got := string(version.Raw()); got != "tags: v0.5.0\n" {
		t.Fatalf("injected-only raw = %q", got)
	}
}
