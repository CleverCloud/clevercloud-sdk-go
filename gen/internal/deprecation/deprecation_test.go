package deprecation

import "testing"

func TestSplit(t *testing.T) {
	cases := []struct {
		name, description, rest, notice string
	}{
		{
			name:        "notice at the end",
			description: "Creation date, in milliseconds since the Unix epoch. Deprecated: read `createdAt`.",
			rest:        "Creation date, in milliseconds since the Unix epoch.",
			notice:      "Deprecated: read `createdAt`.",
		},
		{
			name:        "notice at the start",
			description: "Deprecated: read `zoneId`. Always the same value as `zoneId`, and\n`null` exactly when it is.",
			rest:        "Always the same value as `zoneId`, and\n`null` exactly when it is.",
			notice:      "Deprecated: read `zoneId`.",
		},
		{
			name:        "a period inside the notice does not end it",
			description: "Deprecated: use the update with `{\"features\":{\"csi\":true}}`. Records the enablement.",
			rest:        "Records the enablement.",
			notice:      "Deprecated: use the update with `{\"features\":{\"csi\":true}}`.",
		},
		{
			name:        "notice over two lines",
			description: "Deprecated: no effect;\nwill be removed. Whether autoscaling is enabled",
			rest:        "Whether autoscaling is enabled",
			notice:      "Deprecated: no effect; will be removed.",
		},
		{
			name:        "the notice is the whole description",
			description: "Deprecated: read `zoneId`",
			rest:        "",
			notice:      "Deprecated: read `zoneId`",
		},
		{
			name:        "no notice",
			description: "Creation date.",
			rest:        "Creation date.",
			notice:      Fallback,
		},
		{
			name:        "no description",
			description: "",
			rest:        "",
			notice:      Fallback,
		},
	}
	for _, c := range cases {
		rest, notice := Split(c.description)
		if rest != c.rest || notice != c.notice {
			t.Errorf("%s: Split(%q) = (%q, %q), want (%q, %q)", c.name, c.description, rest, notice, c.rest, c.notice)
		}
	}
}
