package main

import "testing"

// Extra positional arguments are rejected before any side effect
// (export/import/prepare-import must not run).
func TestSettingsCmdRejectsExtraArgs(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"export", "extra"},
		{"export", "-secrets", "extra"},
		{"import", "-file", "x.json", "extra"},
		{"import", "extra"},
		{"prepare-import", "extra"},
		{"bogus"},
	} {
		if code := settingsCmd(args); code != 2 {
			t.Errorf("settingsCmd(%v) = %d, want 2", args, code)
		}
	}
}
