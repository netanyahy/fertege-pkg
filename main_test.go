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

func TestRemoveCleanup(t *testing.T) {
	prev := targetRoot
	defer func() { targetRoot = prev }()
	targetRoot = t.TempDir()

	if err := os.MkdirAll(installedDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir(), 0755); err != nil {
		t.Fatal(err)
	}
	// Create nested package files, a shared file, and a cached archive.
	pkgDir := rootPath("/usr/share/demo/sub")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	pkgFile := filepath.Join(pkgDir, "file.txt")
	sharedFile := rootPath("/usr/share/demo/shared.txt")
	if err := os.WriteFile(pkgFile, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedFile, []byte("s"), 0644); err != nil {
		t.Fatal(err)
	}
	cacheFile := filepath.Join(cacheDir(), "demo-1.0.txz")
	if err := os.WriteFile(cacheFile, []byte("txz"), 0644); err != nil {
		t.Fatal(err)
	}
	// Symlink mimicking a doinst.sh link
	symPath := rootPath("/usr/share/demo/sub/file.link")
	if err := os.Symlink("file.txt", symPath); err != nil {
		t.Fatal(err)
	}

	recA := `{"name":"demo","version":"1.0","filename":"demo-1.0.txz","files":["/usr/share/demo/sub/file.txt","/usr/share/demo/sub/file.link","/usr/share/demo/shared.txt"]}`
	recB := `{"name":"other","version":"1.0","files":["/usr/share/demo/shared.txt"]}`
	if err := saveRecord(filepath.Join(installedDir(), "demo.json"), []byte(recA)); err != nil {
		t.Fatal(err)
	}
	if err := saveRecord(filepath.Join(installedDir(), "other.json"), []byte(recB)); err != nil {
		t.Fatal(err)
	}

	inst := loadInstalled()
	removed, prunedDirs, cacheRemoved, err := removePackageRecord("demo", inst)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("expected 2 removed files (skipping shared), got %d", removed)
	}
	if prunedDirs != 1 {
		t.Fatalf("expected 1 pruned empty dir (/usr/share/demo/sub), got %d", prunedDirs)
	}
	if !cacheRemoved {
		t.Fatal("expected cached archive to be removed")
	}
	if _, err := os.Lstat(pkgDir); !os.IsNotExist(err) {
		t.Fatal("empty subdir should have been removed")
	}
	if _, err := os.Stat(sharedFile); err != nil {
		t.Fatal("shared file owned by other package should remain")
	}
	if _, err := os.Stat(cacheFile); !os.IsNotExist(err) {
		t.Fatal("cache file should have been removed")
	}
	if _, err := os.Stat(filepath.Join(installedDir(), "demo.json")); !os.IsNotExist(err) {
		t.Fatal("installed record should have been removed")
	}
}

func TestResolveRemoveDeps(t *testing.T) {
	idx := &RepoIndex{Packages: []Package{
		{Name: "app", Version: "1", Deps: []string{"liba", "shared", "expl", "bash"}},
		{Name: "liba", Version: "1", Deps: []string{"libb"}},
		{Name: "libb", Version: "1"},
		{Name: "shared", Version: "1"},
		{Name: "expl", Version: "1"},
		{Name: "bash", Version: "1"},
		{Name: "other", Version: "1", Deps: []string{"shared"}},
	}}
	inst := map[string]InstalledRecord{
		"app":    {Name: "app", Reason: "explicit"},
		"liba":   {Name: "liba", Reason: "dep"},
		"libb":   {Name: "libb", Reason: "dep"},
		"shared": {Name: "shared", Reason: "dep"},
		"expl":   {Name: "expl", Reason: "explicit"},
		"bash":   {Name: "bash", Reason: "dep"},
		"other":  {Name: "other", Reason: "explicit"},
	}

	plan, autoDeps := resolveRemoveDeps(idx, inst, []string{"app"})
	want := []string{"app", "liba", "libb"}
	if len(plan) != len(want) {
		t.Fatalf("unexpected -rs plan: got %v, want %v", plan, want)
	}
	for i := range want {
		if plan[i] != want[i] {
			t.Fatalf("plan[%d]: got %q, want %q (full: %v)", i, plan[i], want[i], plan)
		}
	}
	if autoDeps["app"] || !autoDeps["liba"] || !autoDeps["libb"] {
		t.Fatalf("unexpected autoDeps map: %v", autoDeps)
	}
}
