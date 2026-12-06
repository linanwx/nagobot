package config

import "testing"

func TestRootAllowed(t *testing.T) {
	var nilCfg *ExecutorsConfig
	if nilCfg.RootAllowed("discord:a") {
		t.Fatal("nil config must allow nothing")
	}
	cases := []struct {
		roots []string
		key   string
		want  bool
	}{
		{nil, "discord:group", true},
		{[]string{"*"}, "telegram:x", true},
		{[]string{"discord:owner"}, "discord:owner", true},
		{[]string{"discord:owner"}, "discord:group", false},
	}
	for _, c := range cases {
		e := &ExecutorsConfig{AllowedRoots: c.roots}
		if got := e.RootAllowed(c.key); got != c.want {
			t.Errorf("roots=%v key=%s: got %v want %v", c.roots, c.key, got, c.want)
		}
	}
}
