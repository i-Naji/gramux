package configfile

import (
	"testing"
)

func TestDefaultPathHonoursEnvironment(t *testing.T) {
	env := map[string]string{"HOME": "/h"}
	get := func(k string) string { return env[k] }
	if p, _ := DefaultPath(get); p != "/h/.config/gramux/config.json" {
		t.Errorf("home: %s", p)
	}
	env["XDG_CONFIG_HOME"] = "/x"
	if p, _ := DefaultPath(get); p != "/x/gramux/config.json" {
		t.Errorf("xdg: %s", p)
	}
	env["XDG_CONFIG_HOME"] = "relative"
	if p, _ := DefaultPath(get); p != "/h/.config/gramux/config.json" {
		t.Errorf("relative xdg used: %s", p)
	}
	env[EnvConfig] = "/elsewhere/c.json"
	if p, _ := DefaultPath(get); p != "/elsewhere/c.json" {
		t.Errorf("GRAMUX_CONFIG: %s", p)
	}
}
