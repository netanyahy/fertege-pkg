package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateDeps(t *testing.T) {
	idx := &RepoIndex{Packages: []Package{{Name: "xorg", Version: "1", Deps: []string{"driver"}}, {Name: "driver", Version: "1", Deps: []string{"input"}}, {Name: "input", Version: "1", Deps: []string{"driver"}}}}
	inst := map[string]InstalledRecord{"xorg": {Version: "1"}, "driver": {Version: "1"}}
	for _, args := range [][]string{nil, {"xorg"}, {"all"}} {
		plan, err := updatePlan(idx, inst, args)
		if err != nil || len(plan) != 1 || plan[0].Name != "input" {
			t.Fatal(plan, err)
		}
	}
	plan, err := resolveDeps(idx, inst, []string{"xorg"}, true)
	if err != nil || len(plan) != 2 || plan[1].Name != "xorg" {
		t.Fatal(plan, err)
	}
	idx.Packages[0].Version = "2"
	delete(inst, "driver")
	plan, err = updatePlan(idx, inst, nil)
	if err != nil || len(plan) != 3 || plan[0].Name != "input" || plan[1].Name != "driver" || plan[2].Name != "xorg" {
		t.Fatal(plan, err)
	}
	idx.Packages = idx.Packages[:2]
	if _, err = updatePlan(idx, inst, nil); err == nil {
		t.Fatal("missing dependency accepted")
	}
}
func TestEmptyRecord(t *testing.T) {
	prev := targetRoot
	defer func() { targetRoot = prev }()
	targetRoot = t.TempDir()
	if err := os.MkdirAll(installedDir(), 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installedDir(), "vte.json")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	inst := loadInstalled()
	idx := &RepoIndex{Packages: []Package{{Name: "vte", Version: "1"}, {Name: "other", Version: "1"}}}
	recoverEmptyRecords(idx, inst)
	plan, err := updatePlan(idx, inst, nil)
	if err != nil || len(plan) != 1 || plan[0].Name != "vte" {
		t.Fatal(plan, err)
	}
	if err := saveRecord(path, []byte(`{"name":"vte","version":"1"}`)); err != nil {
		t.Fatal(err)
	}
	if loadInstalled()["vte"].Version != "1" {
		t.Fatal("record not saved")
	}
}
