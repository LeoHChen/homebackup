package search

import (
	"regexp"
	"slices"
	"strings"
)

// Read explicit people/face exclusions before either planner sees the query.
// In particular, the words in a negative clause must never boost a match.
const subject = `(?:people|persons?|humans?|faces?|men|man|women|woman)`

var negativeSubject = regexp.MustCompile(`(?i)\b(?:without|excluding|no)\s+(?:any\s+)?(?:visible\s+)?(` + subject + `(?:\s+(?:or|and)\s+` + subject + `)*)\b`)
var subjectWord = regexp.MustCompile(`(?i)\b` + subject + `\b`)

func splitSubjects(q string) (string, []string) {
	var exclude []string
	var positive strings.Builder
	start := 0
	for _, span := range negativeSubject.FindAllStringIndex(q, -1) {
		// A possessive introduces the object being excluded ("no men's hats").
		// Leave that expression to the planner instead of banning people.
		rest := q[span[1]:]
		if strings.HasPrefix(rest, "'") || strings.HasPrefix(rest, "’") {
			continue
		}
		positive.WriteString(q[start:span[0]])
		positive.WriteByte(' ')
		start = span[1]
		for _, word := range subjectWord.FindAllString(strings.ToLower(q[span[0]:span[1]]), -1) {
			switch word {
			case "men", "man":
				word = "men"
			case "women", "woman":
				word = "women"
			case "face", "faces":
				word = "faces"
			default:
				word = "people"
			}
			if !slices.Contains(exclude, word) {
				exclude = append(exclude, word)
			}
		}
	}
	if len(exclude) == 0 {
		return q, nil
	}
	positive.WriteString(q[start:])
	return strings.Trim(strings.Join(strings.Fields(positive.String()), " "), " ,;:.!?"), exclude
}

var visiblePeople = regexp.MustCompile(`\b(person|people|persons|humans?|men|women|man|woman|boys?|girls?|children|child|crowds?|hikers?|pedestrians?|couple|selfie|portraits?)\b`)
var visibleFace = regexp.MustCompile(`\b(faces?|selfies?|portraits?)\b`)
var visibleMan = regexp.MustCompile(`\b(man|men|gentleman|gentlemen)\b`)
var visibleWoman = regexp.MustCompile(`\b(woman|women|lady|ladies)\b`)

// Body details can be explicitly requested while portraits are excluded.
var bodyDetail = regexp.MustCompile(`\b(?:person|man|woman|hiker|people|men|women)(?:['’]s|s['’])\s+(?:(?:bare|muddy|lower|booted)\s+)?(?:legs?|feet|foot|hands?|boots?|shoes?)\b`)

func excludesSubject(exclude []string, d *doc, people *People) bool {
	// Check descriptions and tags; text printed on a sign is not visual evidence.
	evidence := bodyDetail.ReplaceAllString(negativeSubject.ReplaceAllString(d.lower, ""), "")
	both := slices.Contains(exclude, "men") && slices.Contains(exclude, "women")
	for _, word := range exclude {
		switch word {
		case "people":
			if len(people.In(d.sha)) > 0 || visiblePeople.MatchString(evidence) {
				return true
			}
		case "faces":
			if len(people.In(d.sha)) > 0 || visibleFace.MatchString(evidence) {
				return true
			}
		case "men":
			if visibleMan.MatchString(evidence) {
				return true
			}
		case "women":
			if visibleWoman.MatchString(evidence) {
				return true
			}
		}
	}
	// In an ungendered selfie a detected face is evidence of a person. We
	// never use a face to assign gender for a single-gender exclusion.
	return both && (len(people.In(d.sha)) > 0 || visiblePeople.MatchString(evidence))
}
