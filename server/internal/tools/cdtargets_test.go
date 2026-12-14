package tools

import (
	"reflect"
	"testing"
)

func TestCdTargets(t *testing.T) {
	const proj = "/p/proj"
	cases := []struct {
		cmd, start string
		want       []CdTarget
	}{
		{"cd /p/proj && ls", proj, []CdTarget{{"/p/proj", "/p/proj", true}}},
		{"cd '/p/proj/tmp/x' && git status", "/p/proj/sub", []CdTarget{{"/p/proj/tmp/x", "/p/proj/tmp/x", true}}},
		{"cd /etc && cat passwd", proj, []CdTarget{{"/etc", "/etc", false}}},
		{"cd ../other", proj, []CdTarget{{"../other", "/p/other", false}}},
		{"cd tmp/verify && cd clean/a", proj, []CdTarget{
			{"tmp/verify", "/p/proj/tmp/verify", true},
			{"clean/a", "/p/proj/tmp/verify/clean/a", true},
		}},
		// Inside from the last cd, but not if (cd a/b) didn't carry over.
		{"(cd a/b); cd ../..", proj, []CdTarget{{"a/b", "/p/proj/a/b", true}, {"../..", "/p/proj", false}}},
		{"cd /etc; cd -- x", proj, []CdTarget{{"/etc", "/etc", false}, {"x", "/etc/x", false}}},
		{"cd $HOME && cd src", proj, []CdTarget{{"", "", false}, {"src", "", false}}},
		{"cd ~/x", proj, []CdTarget{{"~/x", "", false}}},
		{"cd", proj, []CdTarget{{"", "", false}}},
		{"cd -", proj, []CdTarget{{"-", "", false}}},
		{"ls", proj, nil},
		{"cd 'unterminated", proj, nil},
	}
	for _, c := range cases {
		if got := CdTargets(c.cmd, c.start, proj); !reflect.DeepEqual(got, c.want) {
			t.Errorf("CdTargets(%q) = %+v, want %+v", c.cmd, got, c.want)
		}
	}
}
