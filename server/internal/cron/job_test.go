package cron

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAllowDeny(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	j, err := Parse([]byte("---\nschedule: daily at 9\nallow: [\"gh pr merge*\", \"gh pr review --approve*\"]\ndeny: [\"git push --force*\"]\n---\nMerge bumps.\n"), now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(j.Allow, []string{"gh pr merge*", "gh pr review --approve*"}) || !slices.Equal(j.Deny, []string{"git push --force*"}) {
		t.Fatalf("job %+v", j)
	}
	// Written back as it was.
	again, err := Parse(Format(SpecOf(j)), now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(again.Allow, j.Allow) || !slices.Equal(again.Deny, j.Deny) {
		t.Fatalf("round trip %+v\n%s", again, Format(SpecOf(j)))
	}
	if _, err := Parse([]byte("---\nschedule: daily at 9\nallow: [\" \"]\n---\nx\n"), now); err == nil || !strings.Contains(err.Error(), "allow: empty pattern") {
		t.Fatalf("empty pattern: %v", err)
	}
}
