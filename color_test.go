package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlanColors(t *testing.T) {
	inst := map[string]InstalledRecord{"app": {Reason: "explicit"}, "lib": {Reason: "dep"}, "legacy": {}}
	plan := []Package{{Name: "app"}, {Name: "lib"}, {Name: "legacy"}, {Name: "new"}}
	cfg := &WCLConfig{}
	for _, tc := range []struct {
		update bool
		args   []string
		want   string
	}{
		{false, []string{"app", "legacy"}, "CDCD"},
		{true, []string{"lib"}, "DCDD"},
		{true, nil, "CD-D"},
		{true, []string{"all"}, "CD-D"},
	} {
		markPlan(plan, tc.args, inst, tc.update)
		for i, p := range plan {
			cfg.Pkg.Color = "always"
			want := map[byte]string{'C': "\033[38;5;251mx\033[0m", 'D': "\033[38;5;245mx\033[0m", '-': "x"}[tc.want[i]]
			if got := p.label(cfg, "x"); got != want {
				t.Fatalf("%v %s got %q want %q", tc, p.Name, got, want)
			}
			cfg.Pkg.Color = "never"
			if p.label(cfg, "x") != "x" {
				t.Fatal("color=never ignored")
			}
			b, _ := json.Marshal(p)
			if strings.Contains(string(b), "displayColor") {
				t.Fatal("display state persisted")
			}
		}
	}
	t.Setenv("NO_COLOR", "1")
	cfg.Pkg.Color = "auto"
	if plan[0].label(cfg, "app") != "app" {
		t.Fatal("NO_COLOR ignored")
	}
}
