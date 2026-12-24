package agent

import (
	"encoding/json"
	"testing"
)

func TestWaits(t *testing.T) {
	for command, want := range map[string]bool{
		"sleep 5; cat log": true, "make\nsleep 0.5": true, "sleep $n": true, `python3 -c "import time; time.sleep(5)"`: true,
		"echo sleep": false, "cat sleep.go": false, "grep -r sleep .": false,
	} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		if waits.Match(raw) != want {
			t.Errorf("%s: want %v", command, want)
		}
	}
}
