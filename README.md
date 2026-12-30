# Fertege

Static Go package manager (`CGO_ENABLED=0`) for **White Cat Linux** backed by [https://pkg.ptzcats.ru/]
(https://pkg.ptzcats.ru/).
[https://pkg.wclinux.site]
(https://pkg.wclinux.site)
[https://pkg.wclinux.top]
(https//pkg.wclinux.top)

## Build

```sh
CGO_ENABLED=0 go build -ldflags="-s -w" -o fertege .
```

## Usage

```sh
sudo fertege sync
fertege -l [--installed]
fertege -s <query>
fertege -i <pkg>
sudo fertege -a [-y] <pkg>...
sudo fertege -au [-y] [pkg...|all]
sudo fertege -r [-y] <pkg>...
sudo fertege -rs [-y] <pkg>...
fertege --config
sudo fertege --init-config
sudo fertege edit
sudo fertege apply [--dry-run] [--no-pkg] [-y]
```

## Global Configuration (`/etc/wcl.conf`)

On the first root invocation, `fertege` automatically detects the current system
and generates `/etc/wcl.conf` if it does not exist yet (see [wcl.conf.example](wcl.conf.example)).
System settings (`hostname`, `timezone`, `locale`, `su = sudo|doas|both`, `wm = dwm|xfce|kde|gnome|...`,
`zram`, `packages`, etc.) are applied live via `sudo fertege apply` or `sudo make-wcl apply`.

Use `fertege -s lsd` to search and `sudo fertege -a lsd` to install.
The named commands remain available for scripts.

## Updates and dependency repair

Starting with 1.0.2, use `-au` to update packages.

Since 1.1.1, `-au` skips older package versions, including dependencies. Numeric releases are compared before build numbers. For `git.<hash>` packages, increment the build number for each revision. An explicit `-a` still reinstalls the requested package from the active index.

`sudo fertege -au` checks the complete dependency graph of installed packages,
even when their versions are unchanged. Use `sudo fertege -au xorg-server`
to limit the check to one package and its dependencies. Empty installation
records are scheduled for reinstallation. Archives are downloaded and verified
before installation starts. This does not verify individual installed files.

## Terminal output

Fertege 1.1.3 shows requested packages in light gray and dependencies in darker gray.
When updating all packages, it uses the recorded installation reason.
Packages without a recorded reason keep the terminal's default color.

Since 1.1.4, single downloads show the package name, size, speed, progress bar
and percentage on one line when the terminal is wide enough.

With `progress_style = bar`, parallel downloads show one progress bar per active
package and a total row. Use `progress_style = simple` for line-by-line output.
Set `color = never` in the `[pkg]` section of `/etc/wcl.conf` to disable colors.

## Package renames

Since 1.1.2, install and update follow previous_names for renamed WCL packages. The original installed record is saved with a .before-rename suffix. After upgrading from an earlier client, run fertege -au again to apply renames.

## License

BSD-2-Clause — see [LICENSE](LICENSE).
