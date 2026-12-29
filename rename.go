package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var validLabel = regexp.MustCompile("^[A-Za-z0-9+_.-]+$")

// Only rekey an existing installation. No payload, version or ownership changes.
func migrateNames(idx *RepoIndex, inst map[string]InstalledRecord, args []string) error {
	live := map[string]bool{}
	for _, p := range idx.Packages {
		live[p.Name] = true
	}
	aliases := map[string]string{}
	moves := map[string]string{}
	for _, p := range idx.Packages {
		if p.Category != "wcl" || len(p.PreviousNames) == 0 {
			continue
		}
		for _, old := range p.PreviousNames {
			for _, name := range []string{old, p.Name} {
				if !validLabel.MatchString(name) || name == "." || name == ".." {
					return fmt.Errorf("invalid rename label %q", name)
				}
			}
			if live[old] || aliases[old] != "" {
				return fmt.Errorf("ambiguous former package name %q", old)
			}
			aliases[old] = p.Name
			if _, exists := inst[old]; !exists {
				continue
			}
			if _, exists := inst[p.Name]; exists || moves[p.Name] != "" {
				fmt.Fprintf(os.Stderr, "warning: conflicting installed records for %s and %s; retaining both\n", old, p.Name)
				moves[p.Name] = "!"
				continue
			}
			moves[p.Name] = old
		}
	}
	for name, old := range moves {
		if old == "!" {
			continue
		}
		if targetRoot == "/" && os.Geteuid() != 0 {
			return fmt.Errorf("root privileges required to migrate %s", old)
		}
		src := filepath.Join(installedDir(), old+".json")
		dst := filepath.Join(installedDir(), name+".json")
		rec := inst[old]
		rec.Name = name
		if strings.HasPrefix(rec.Filename, old+"-") {
			rec.Filename = name + strings.TrimPrefix(rec.Filename, old)
		}
		raw, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return err
		}
		// Publish without overwriting an existing record, even on concurrent updates.
		staged, err := os.MkdirTemp(installedDir(), ".rename-")
		if err != nil {
			return err
		}
		tmp := filepath.Join(staged, "record")
		err = saveRecord(tmp, raw)
		if err == nil {
			err = os.Link(tmp, dst)
		}
		os.RemoveAll(staged)
		if err != nil {
			return err
		}
		if err = os.Rename(src, src+".before-rename"); err != nil {
			os.Remove(dst)
			return err
		}
		delete(inst, old)
		inst[name] = rec
		fmt.Printf("Renamed %s -> %s\n", old, name)
	}
	for i, name := range args {
		if next, ok := aliases[name]; ok {
			args[i] = next
		}
	}
	return nil
}
