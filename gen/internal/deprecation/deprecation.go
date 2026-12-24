// Package deprecation turns what the OpenAPI document says of a deprecated
// element into the notice Go tools read: a paragraph of the doc comment that
// starts with "Deprecated: " (https://go.dev/wiki/Deprecated).
//
// The document only carries a `deprecated: true` flag. What to use instead is
// written in the description, as a sentence starting with "Deprecated:", at its
// start or at its end. Left there, a field's notice sits in a trailing comment,
// cut at a hundred characters, where no tool looks for it. It is the single
// source of the rule for the three generators.
package deprecation

import (
	"regexp"
	"strings"
)

// Fallback is the notice of an element the document flags without a sentence
// saying what replaces it.
const Fallback = "Deprecated: the API marks it as deprecated, without naming a replacement."

const marker = "Deprecated:"

// sentenceEnd matches the end of a sentence followed by the start of the next.
var sentenceEnd = regexp.MustCompile(`\.\s+\p{Lu}`)

// Split takes the notice out of the description of a deprecated element. It
// returns the description without it, and the notice as one line starting with
// "Deprecated: ", Fallback when the description holds none.
func Split(description string) (rest string, notice string) {
	start := strings.Index(description, marker)
	if start < 0 {
		return strings.TrimSpace(description), Fallback
	}

	end := len(description)
	if loc := sentenceEnd.FindStringIndex(description[start:]); loc != nil {
		// keep the period, leave the next sentence
		end = start + loc[0] + 1
	}

	notice = strings.Join(strings.Fields(description[start:end]), " ")
	rest = strings.TrimSpace(description[:start]) + " " + strings.TrimSpace(description[end:])
	return strings.TrimSpace(rest), notice
}
