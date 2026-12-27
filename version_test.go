package main

import "testing"

func TestStaleMirror(t *testing.T) {
	idx := &RepoIndex{Packages: []Package{
		{Name: "fertege", Version: "1.0.0-1", Deps: []string{"make-wcl"}},
		{Name: "make-wcl", Version: "1.7.9-1"},
		{Name: "app", Version: "2-1", Deps: []string{"fertege"}},
	}}
	inst := map[string]InstalledRecord{"fertege": {Version: "1.1.0-1"}, "make-wcl": {Version: "1.8.0-1"}, "app": {Version: "1-1"}}
	for _, args := range [][]string{nil, {"all"}, {"app"}, {"fertege"}} {
		plan, err := updatePlan(idx, inst, args)
		if err != nil {
			t.Fatal(err)
		}
		if len(args) == 1 && args[0] == "fertege" {
			if len(plan) != 0 {
				t.Fatal(plan)
			}
		} else if len(plan) != 1 || plan[0].Name != "app" {
			t.Fatal(plan)
		}
	}
}

func TestNewer(t *testing.T) {
	for _, pair := range [][2]string{
		{"1.10.0-1", "1.9.9-10"}, {"1.2-10_SBo", "1.2-2_SBo"},
		{"1.1.1-1", "1.1.0-99"}, {"2.0-1", "2.0rc1-2"},
		{"git.134fa0ebb58e-6", "git.44db9d691229-2"},
	} {
		if !newer(pair[0], pair[1]) || newer(pair[1], pair[0]) {
			t.Error(pair)
		}
	}
	for _, v := range []string{"1.0-1", "1.0-01", "1.0-1_SBo"} {
		if newer(v, "1.0-1") {
			t.Error(v)
		}
	}
}
