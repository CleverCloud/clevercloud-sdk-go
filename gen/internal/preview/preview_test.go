package preview

import "testing"

func TestSplit(t *testing.T) {
	cases := []struct {
		name, description, rest, notice string
	}{
		{
			name:        "notice at the start",
			description: "Preview: this operation may still change, breaking changes included, before it becomes generally available. Reads an add-on. Answers 404 for an unknown one.",
			rest:        "Reads an add-on. Answers 404 for an unknown one.",
			notice:      "Preview: this operation may still change, breaking changes included, before it becomes generally available.",
		},
		{
			name:        "notice alone, over two lines",
			description: "Preview: may change\nwithout notice.",
			rest:        "",
			notice:      "Preview: may change without notice.",
		},
		{
			name:        "no notice",
			description: "Returns the invoice preview of an order. Preview: not a notice here.",
			rest:        "Returns the invoice preview of an order. Preview: not a notice here.",
			notice:      OperationFallback,
		},
		{
			name:        "no description",
			description: "",
			rest:        "",
			notice:      OperationFallback,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rest, notice := Split(c.description)
			if rest != c.rest {
				t.Errorf("rest = %q, want %q", rest, c.rest)
			}
			if notice != c.notice {
				t.Errorf("notice = %q, want %q", notice, c.notice)
			}
		})
	}
}

func TestMarked(t *testing.T) {
	if Marked(nil) || Marked(map[string]any{Extension: "true"}) {
		t.Error("an absent or non-boolean mark counts as preview")
	}
	if !Marked(map[string]any{Extension: true}) {
		t.Error("the mark is not read")
	}
}
