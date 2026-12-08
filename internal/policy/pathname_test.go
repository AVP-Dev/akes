package policy

import "testing"

func TestPathNamedInText(t *testing.T) {
	cases := []struct {
		text, candidate string
		want            bool
	}{
		{"удали /data/backup2", "/data/backup", false}, // prefix must not match
		{"удали /data/backup и /data/backup2", "/data/backup", true},
		{"создай папку ~/work/demo", "~/work/demo", true},
		{"создай папку ~/work/demo2", "~/work/demo", false},     // longer name must not match
		{"remove /mnt/disk/work/", "/mnt/disk/work", true},      // trailing slash tolerated
		{"delete /mnt/disk/workspace", "/mnt/disk/work", false}, // sibling prefix
		{"удали /etc", "/etc", true},
		{"nothing here", "/data/x", false},
		// A trailing period is ambiguous (sentence punctuation vs. ".bak"-style extension); we bias
		// to NOT auto-authorize and fall back to the approval card.
		{"путь: /home/u/file.txt.", "/home/u/file.txt", false},
		{"путь /home/u/file.txt.bak", "/home/u/file.txt", false},
		{"путь /home/u/file.txt ", "/home/u/file.txt", true}, // space boundary
		{"go to /", "/", false}, // trivial candidate rejected
		{"visit /data", "", false},
	}
	for _, tc := range cases {
		if got := PathNamedInText(tc.text, tc.candidate); got != tc.want {
			t.Errorf("PathNamedInText(%q, %q) = %v, want %v", tc.text, tc.candidate, got, tc.want)
		}
	}
}
