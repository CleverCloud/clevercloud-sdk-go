package main

import "testing"

func TestResolveAPIVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		override, info, want string
		wantErr              bool
	}{
		"from the document":       {info: "2026-11-27", want: "2026-11-27"},
		"override wins":           {override: "2026-10-01", info: "2026-11-27", want: "2026-10-01"},
		"override fixes a semver": {override: "2026-10-01", info: "0.1.0", want: "2026-10-01"},
		"semver document":         {info: "0.1.0", wantErr: true},
		"missing":                 {wantErr: true},
		"date and time":           {info: "2026-11-27T00:00:00Z", wantErr: true},
		"not padded":              {info: "2026-1-5", wantErr: true},
		"invalid override":        {override: "27/11/2026", info: "2026-11-27", wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := resolveAPIVersion(tc.override, tc.info)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want an error: %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("date = %q, want %q", got, tc.want)
			}
		})
	}
}
