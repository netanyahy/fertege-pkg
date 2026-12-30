// SPDX-License-Identifier: BSD-2-Clause
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type SourceInfo struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func buildSettings(cfg *WCLConfig) (string, string, error) {
	b := cfg.Sections["build"]
	flags := b["cflags"]
	if flags == "" {
		flags = "-O2 -pipe"
	}
	jobs := b["jobs"]
	if jobs == "" || jobs == "auto" {
		jobs = strconv.Itoa(runtime.NumCPU())
	}
	if n, e := strconv.Atoi(jobs); e != nil || n < 1 {
		return "", "", fmt.Errorf("invalid [build] jobs: %q", jobs)
	}
	return flags, jobs, nil
}

func fetchSource(s *SourceInfo, cfg *WCLConfig, path string) error {
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(s.SHA256) || s.Size <= 0 {
		return fmt.Errorf("invalid source metadata")
	}
	resp, _, err := httpGetFromMirrors(cfg, "src/"+s.SHA256+".tar")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(io.LimitReader(resp.Body, s.Size+1))
	err = copyDownload(f, resp, s.Size, cfg, false, nil)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return err
	}
	if info.Size() != s.Size || sum != s.SHA256 {
		return fmt.Errorf("source size or SHA256 mismatch")
	}
	return os.Chmod(path, 0644)
}

const makepkg = `#!/bin/bash
set -eu
test ! -e /out/package.txz || { echo "Multiple outputs unsupported" >&2; exit 1; }
test -n "$(find . -type f ! -path './install/*' -print -quit)"
tar --numeric-owner --owner=0 --group=0 -cJf /out/package.txz .
`

// Some packages install only the versioned SONAME. Keep compatibility links
// inside the build sandbox and prefer existing development links in all paths.
const linkerCompat = `
linker_compat() {
 local dest="$1" soname name libdir
 shift
 mkdir "$dest"
 for soname in libtinfo.so.6 libmnl.so.0 libiniparser.so.4; do
  name=${soname%.*}
  for libdir in "$@"; do
   if test -f "$libdir/$name"; then continue 2; fi
  done
  for libdir in "$@"; do
   if test -f "$libdir/$soname"; then
    ln -s "$libdir/$soname" "$dest/$name"
    break
   fi
  done
 done
 export LIBRARY_PATH="$dest"
}
`

func compileLocal(dir string, p Package, flags, jobs string) error {
	if err := os.WriteFile(dir+"/makepkg", []byte(makepkg), 0755); err != nil {
		return err
	}
	if err := os.Chmod(dir+"/makepkg", 0755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0711); err != nil {
		return err
	}
	for _, sub := range []string{"/out", "/work"} {
		if err := os.Mkdir(dir+sub, 0700); err != nil {
			return err
		}
		if os.Geteuid() == 0 {
			if err := os.Chown(dir+sub, 65534, 65534); err != nil {
				return err
			}
		}
	}
	args := []string{
		"--unshare-all", "--die-with-parent", "--new-session", "--uid", "0", "--gid", "0", "--clearenv",
		"--ro-bind", "/usr", "/usr",
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/lib", "/lib",
		"--ro-bind", "/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev",
		"--bind", dir + "/work", "/tmp",
		"--bind", dir + "/out", "/out",
		"--ro-bind", dir + "/makepkg", "/sbin/makepkg",
		"--ro-bind", dir + "/source.tar", "/input.tar",
		"--dir", "/tmp/home",
		"--dir", "/tmp/recipe", "--chdir", "/tmp/recipe",
	}
	for _, file := range []string{"/etc/passwd", "/etc/group", "/etc/ld.so.cache", "/etc/localtime"} {
		args = append(args, "--ro-bind-try", file, file)
	}
	v, build, _ := strings.Cut(p.Version, "-")
	env := map[string]string{
		"PATH":                       "/sbin:/usr/lib64/go/bin:/usr/local/bin:/usr/bin:/usr/sbin",
		"HOME":                       "/tmp/home",
		"LC_ALL":                     "C",
		"MAGIC":                      "/usr/share/misc/magic.mgc",
		"TMP":                        "/tmp",
		"OUTPUT":                     "/out",
		"ARCH":                       p.Arch,
		"VERSION":                    v,
		"BUILD":                      strings.Split(build, "_")[0],
		"PKGTYPE":                    "txz",
		"CFLAGS":                     flags,
		"CXXFLAGS":                   flags,
		"CGO_CFLAGS":                 flags,
		"CGO_CXXFLAGS":               flags,
		"WCL_CFLAGS":                 flags,
		"JOBS":                       jobs,
		"NUMJOBS":                    "-j" + jobs,
		"MAKEFLAGS":                  "-j" + jobs,
		"CMAKE_BUILD_PARALLEL_LEVEL": jobs,
		"GOMAXPROCS":                 jobs,
		"CARGO_BUILD_JOBS":           jobs,
	}
	for k, val := range env {
		args = append(args, "--setenv", k, val)
	}
	args = append(args, "/bin/bash", "-ec", `tar xf /input.tar --no-same-owner
if ! command -v lzip >/dev/null; then
 printf '%s\n' '#!/bin/sh' 'exec xz --format=lzip -dc' >/tmp/lzip
 chmod +x /tmp/lzip
 export PATH="$PATH:/tmp"
fi
`+linkerCompat+`
linker_compat /tmp/compat /usr/lib /usr/lib64 /lib64
export TAR_OPTIONS=--no-same-owner
bash wcl-build.sh`)
	cmd := exec.Command("/usr/bin/bwrap", args...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("local build failed: %w", err)
	}
	st, err := os.Lstat(dir + "/out/package.txz")
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return fmt.Errorf("recipe did not produce a package")
	}
	return exec.Command("tar", "-tJf", dir+"/out/package.txz").Run()
}

type installMode int

const (
	binaryInstall installMode = iota
	preferSource
	requireSource
)

func chooseMode(args []string, prefer, strict bool) ([]string, installMode, error) {
	var names []string
	binary := false
	for _, arg := range args {
		if arg == "--binary" || arg == "-gb" {
			binary = true
		} else {
			names = append(names, arg)
		}
	}
	switch {
	case binary && strict:
		return nil, 0, fmt.Errorf("-gb/--binary conflicts with -src or --build-only")
	case strict:
		return names, requireSource, nil
	case prefer && !binary:
		return names, preferSource, nil
	default:
		return names, binaryInstall, nil
	}
}

func splitSourceFlags(raw []string) ([]string, bool, bool) {
	// Allow -gb as a standalone install command, just like -src.
	binaryFirst := len(raw) > 0 && (raw[0] == "-gb" || raw[0] == "--binary")
	var args []string
	source, only := false, false
	for _, a := range raw {
		if a == "--build-only" {
			source = true
		}
		if a == "-src" {
			source = true
			continue
		}
		args = append(args, a)
	}
	if !source && !binaryFirst {
		return raw, false, false
	}
	if binaryFirst {
		args = args[1:]
	}
	args, yes := splitYesFlag(args)
	var clean []string
	for _, a := range args {
		if a == "--build-only" {
			only = true
			continue
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 || (clean[0] != "-au" && clean[0] != "update" && clean[0] != "-a" && clean[0] != "install") {
		clean = append([]string{"-a"}, clean...)
	}
	if binaryFirst {
		clean = append(clean, raw[0])
	}
	if yes {
		clean = append(clean, "-y")
	}
	return clean, source, only
}

func sourceInstallPlan(idx *RepoIndex, inst map[string]InstalledRecord, args []string, mode installMode) ([]Package, error) {
	plan, err := resolveDeps(idx, inst, args, true)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, p := range plan {
		if mode == requireSource && p.Source == nil {
			missing = append(missing, p.Name+" "+p.Version)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing source recipes: %s (try sync). No binary fallback", strings.Join(missing, ", "))
	}
	markPlan(plan, args, inst, false)
	return plan, nil
}

func cmdSource(args []string, yes, only bool, mode installMode) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fertege -src [-y] [--build-only] <pkg>...")
	}
	idx, err := loadIndex()
	if err != nil {
		return err
	}
	inst := loadInstalled()
	if !only {
		if err := migrateNames(idx, inst, args); err != nil {
			return err
		}
	}
	plan, err := sourceInstallPlan(idx, inst, args, mode)
	if err != nil {
		return err
	}
	explicit := map[string]bool{}
	for _, name := range args {
		explicit[name] = true
	}
	return sourcePlan(plan, inst, explicit, yes, only, mode)
}

// A missing recipe also blocks updates that require it, including cycles.
func blockedUpdates(plan []Package) map[string]string {
	blocked := map[string]string{}
	for _, p := range plan {
		if p.Source == nil {
			blocked[p.Name] = "missing source recipe"
		}
	}
	for {
		count := len(blocked)
		for _, p := range plan {
			if blocked[p.Name] != "" {
				continue
			}
			for _, d := range p.Deps {
				if blocked[d] != "" {
					blocked[p.Name] = "requires skipped " + d
					break
				}
			}
		}
		if count == len(blocked) {
			return blocked
		}
	}
}

func sourcePlan(plan []Package, inst map[string]InstalledRecord, explicit map[string]bool, yes, only bool, mode installMode) error {
	cfg := loadWCLConfig()
	flags, jobs, err := buildSettings(cfg)
	if err != nil {
		return err
	}
	if !only && (targetRoot != "/" || os.Geteuid() != 0) {
		return fmt.Errorf("installation requires root on the running system. Use --build-only to compile without installation")
	}
	action := "install"
	blocked := map[string]string{}
	if explicit == nil {
		action = "update"
		if mode == requireSource {
			blocked = blockedUpdates(plan)
		}
	}
	fmt.Printf("Local source %s: CFLAGS=%s  jobs=%s\n", action, flags, jobs)
	var names []string
	var selected []Package
	var total int64
	for _, p := range plan {
		if why := blocked[p.Name]; why != "" {
			fmt.Printf("  skip %s: %s\n", p.Name, why)
			continue
		}
		if filepath.Base(p.Filename) != p.Filename || !strings.HasSuffix(p.Filename, ".txz") {
			return fmt.Errorf("invalid filename")
		}
		size, kind := p.Size, "no recipe, binary requires confirmation"
		if p.Source != nil {
			size, kind = p.Source.Size, "source"
		}
		if explicit != nil && !explicit[p.Name] {
			kind = "dependency, " + kind
		}
		ver := p.Version
		if old, ok := inst[p.Name]; ok {
			ver = old.Version + " -> " + ver
		}
		fmt.Printf("  %s (%s) [%s, %s]\n", p.label(cfg, p.Name), ver, kind, formatSize(size))
		names = append(names, p.Name)
		selected = append(selected, p)
		total += size
	}
	if len(selected) == 0 {
		return fmt.Errorf("no buildable updates")
	}
	fmt.Println("Estimated download:", formatSize(total))
	prompt := "Build locally and install? [y/N]: "
	if only {
		prompt = "Build locally without installing? [y/N]: "
	}
	if !yes && !(mode == preferSource && cfg.Pkg.AutoConfirm) && !confirmPrompt(prompt, false) {
		fmt.Println("Aborted.")
		return nil
	}
	if !only {
		if err = ensureDirs(); err != nil {
			return err
		}
		runHooks(cfg, "pre", action, names)
	}
	for _, p := range selected {
		reason := ""
		if explicit[p.Name] {
			reason = "explicit"
		} else if _, exists := inst[p.Name]; !exists {
			reason = "dep"
		}
		if p.Source != nil {
			fmt.Println("Building locally:", p.Name)
		}
		err = buildOne(p, cfg, flags, jobs, reason, only)
		err = offerBinary(p, mode, only, err, func() error { return installPackage(p, reason, cfg) })
		if err != nil {
			return fmt.Errorf("%s: %w", p.Name, err)
		}
		if !only && cfg.Pkg.RunLdconfig {
			runLdconfig()
		}
	}
	if !only {
		runHooks(cfg, "post", action, names)
	}
	if len(blocked) > 0 {
		return fmt.Errorf("%d updates skipped, no binary fallback", len(blocked))
	}
	return nil
}

// A failed installation may have changed files already. Only failures before
// installation, and never integrity errors, are eligible for a binary retry.
type buildFailure struct{ error }

func (e buildFailure) Unwrap() error { return e.error }

func offerBinary(p Package, mode installMode, only bool, err error, install func() error) error {
	var failure buildFailure
	if mode != preferSource || only || !errors.As(err, &failure) {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s: %v\n", p.Name, err)
	if !confirmPrompt(fmt.Sprintf("Install repository binary %s %s (%s) instead? [y/N]: ", p.Name, p.Version, formatSize(p.Size)), false) {
		return fmt.Errorf("%w; binary declined (retry with fertege -gb %s)", err, p.Name)
	}
	return install()
}

func buildOne(p Package, cfg *WCLConfig, flags, jobs, reason string, only bool) error {
	if p.Source == nil {
		return buildFailure{errors.New("missing source recipe")}
	}
	dir, err := os.MkdirTemp("/tmp", "fertege-src-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = fetchSource(p.Source, cfg, dir+"/source.tar"); err != nil {
		return err
	}
	if err = compileLocal(dir, p, flags, jobs); err != nil {
		return buildFailure{err}
	}
	path := dir + "/out/package.txz"
	if only {
		in, e := os.Open(path)
		if e != nil {
			return e
		}
		defer in.Close()
		out, e := os.OpenFile(p.Filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, in)
		ce := out.Close()
		if e != nil || ce != nil {
			os.Remove(p.Filename)
			return fmt.Errorf("cannot write %s", p.Filename)
		}
		fmt.Println("Built", p.Filename)
		return nil
	}
	p.SHA256, err = fileSHA256(path)
	if err != nil {
		return err
	}
	return installArchive(p, reason, cfg, path)
}
