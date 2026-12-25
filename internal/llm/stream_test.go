package llm

import "testing"

func TestOnlyNearbyModelsMayBeSilentForLong(t *testing.T) {
	for url, local := range map[string]bool{
		"http://GPU.LOCAL/v1":       true,
		"http://127.0.0.1:11434/v1": true, "http://localhost:8080/v1": true, "http://[::1]:1/v1": true, "http://192.168.1.5/v1": true,
		"http://10.0.0.2/v1": true, "http://ollama:11434/v1": true, "http://gpu.local/v1": true, "http://host.docker.internal:1/v1": true,
		"https://api.openai.com/v1": false, "https://openrouter.ai/api/v1": false, "http://8.8.8.8/v1": false, "https://local.example.com/v1": false,
	} {
		want := hostedSilence
		if local {
			want = LocalSilence
		}
		if got := maxSilence(url, true); got != want {
			t.Errorf("%s: %s, want %s", url, got, want)
		}
		if got := maxSilence(url, false); got != LocalSilence {
			t.Errorf("%s without streaming: %s", url, got)
		}
	}
}
