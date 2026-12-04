package search

import (
	"slices"
	"testing"
)

func TestExplicitSubjectExclusions(t *testing.T) {
	for _, tc := range []struct {
		q, want string
		exclude []string
	}{
		{"red umbrellas; no men or women", "red umbrellas", []string{"men", "women"}},
		{"without any faces, yellow flowers", "yellow flowers", []string{"faces"}},
		{"no people", "", []string{"people"}},
		{"no men's hats", "no men's hats", nil},
		{"snowpeople on a hill", "snowpeople on a hill", nil},
	} {
		q, ex := splitSubjects(tc.q)
		if q != tc.want || !slices.Equal(ex, tc.exclude) {
			t.Errorf("%q => %q %v", tc.q, q, ex)
		}
	}
	people := &People{bySHA: map[string][]*Face{"detected": {{}}}}
	for _, tc := range []struct {
		caption, sha string
		exclude      []string
		reject       bool
	}{
		{"two women share an umbrella", "x", []string{"men", "women"}, true},
		{"a person's muddy boots on a mat", "x", []string{"men", "women"}, false},
		{"an empty umbrella stand with no people", "x", []string{"people"}, false},
		{"a sunny park", "detected", []string{"faces"}, true},
		{"a sunny park", "detected", []string{"men"}, false},
		{"a mannequin wearing a snowman hat", "x", []string{"men"}, false},
	} {
		d := doc{sha: tc.sha, lower: tc.caption, lowerText: "women and men"}
		if got := excludesSubject(tc.exclude, &d, people); got != tc.reject {
			t.Errorf("%q, exclude %v: rejected=%v", tc.caption, tc.exclude, got)
		}
	}
}
