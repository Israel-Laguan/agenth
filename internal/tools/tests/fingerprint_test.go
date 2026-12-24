package tests

import (
	"encoding/json"
	"testing"
	"time"
)

func TestFingerprint(t *testing.T) {
	s, _, err := newSet(t)
	if err != nil {
		t.Fatal(err)
	}
	run := func(command string) {
		t.Helper()
		time.Sleep(20 * time.Millisecond) // the clock of a file system is coarse
		raw, _ := json.Marshal(map[string]string{"command": command})
		if out, err := call(s, "bash", string(raw)); err != nil {
			t.Fatalf("%s: %q, %v", command, out, err)
		}
	}
	run("umask 022; echo one > f; echo two > g; mkdir .git")
	last := s.Fingerprint()
	for _, c := range []struct {
		command string
		changed bool
	}{
		{"cat f", false},
		{"echo x > .git/log", false},
		{"echo 1 > f", true},
		{"touch -r f ref; echo 2 > f; touch -r ref f; rm ref", true}, // same size and mtime
		{"touch -r f ref; echo 3 > f; touch -r ref f; rm ref", true},
		{"chmod 644 f", false}, // it had that mode, so a loop with this is still a repeat
		{"chmod 644 f", false},
		{"chmod 600 f", true},
		{"rm g", true},
		{"mkdir sub; echo x > sub/.git", false}, // as in a linked worktree
		{"chmod 0 f", true},
		{"chmod 600 f; touch -r f ref; echo 4 > f; touch -r ref f; rm ref; chmod 0 f", true}, // cannot be read
		{"chmod 600 f; touch -r f ref; echo 5 > f; touch -r ref f; rm ref; chmod 0 f", true},
		{"chmod 600 f", true},
		{"true", false},
	} {
		run(c.command)
		now := s.Fingerprint()
		if (now != last) != c.changed {
			t.Errorf("%s: changed %v", c.command, now != last)
		}
		last = now
	}

	// Seen halfway with another time, it is still not what it was at first.
	run("touch -r f .git/ref; echo 4 > f")
	s.Fingerprint()
	run("echo 5 > f; touch -r .git/ref f")
	if s.Fingerprint() == last {
		t.Error("a change with a check in between is missed")
	}
}
