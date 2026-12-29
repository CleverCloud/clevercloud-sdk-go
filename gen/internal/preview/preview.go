// Package preview says, in the doc comments of the SDK, which operations and
// types are in preview: the API publishes them in a document of their own, apart
// from the stable ones, and may change or remove them without notice.
//
// The loader marks what comes from that document with Extension; the three
// generators read the mark through this package, so they word the notice the
// same way.
package preview

import (
	"regexp"
	"strings"
)

// Extension is the key the loader sets, to true, on each operation read from the
// preview document and on each schema only that document defines. It never
// leaves the generator.
const Extension = "x-sdk-preview"

// OperationFallback is the notice of a preview operation whose description does
// not start with one.
const OperationFallback = "Preview: this operation may change or disappear without notice, breaking changes included."

// TypeNotice is the notice of a type only preview operations use.
const TypeNotice = "Preview: only preview operations use this type; it may change or disappear without notice, breaking changes included."

const marker = "Preview:"

// sentenceEnd matches the end of a sentence followed by the start of the next.
var sentenceEnd = regexp.MustCompile(`\.\s+\p{Lu}`)

// Marked tells whether the extensions of an operation, or a schema, carry the mark.
func Marked(extensions map[string]any) bool {
	marked, _ := extensions[Extension].(bool)
	return marked
}

// Split takes the notice out of the description of a preview operation. The
// document opens such a description with a sentence starting with "Preview:";
// left there it is the head of a long paragraph. Split returns the description
// without it, and the notice as one line starting with "Preview: ",
// OperationFallback when the description does not open with one.
func Split(description string) (rest string, notice string) {
	description = strings.TrimSpace(description)
	if !strings.HasPrefix(description, marker) {
		return description, OperationFallback
	}
	end := len(description)
	if loc := sentenceEnd.FindStringIndex(description); loc != nil {
		// keep the period, leave the next sentence
		end = loc[0] + 1
	}
	notice = strings.Join(strings.Fields(description[:end]), " ")
	return strings.TrimSpace(description[end:]), notice
}
