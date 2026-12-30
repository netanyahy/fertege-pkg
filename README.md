# Fertege

Static Go package manager (`CGO_ENABLED=0`) for **White Cat Linux** backed by

https://pkg.ptzcats.ru
https://pkg.wclinux.site
https://pkg.wclinux.top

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
sudo fertege -gb <pkg>...
sudo fertege -a [-gb|--binary] [-y] <pkg>...
sudo fertege -au [-gb|--binary] [-y] [pkg...|all]
sudo fertege -au -src [pkg...|all]
sudo fertege -src <pkg>...
fertege -src --build-only <pkg>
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


## Local source builds
[Browse source packages](https://pkg.ptzcats.ru/src/) · Available since Fertege 1.1.5.

Run `fertege sync` as root to refresh recipe availability. Use `-src` before
or after `-a` or `-au`. The client checks the source archive SHA256 against
the repository index. Use a trusted mirror. Builds require bubblewrap,
user namespaces, a compiler and the project's build tools already installed.
The isolated build runs offline with the host's /usr mounted read-only.
Set `jobs` and `cflags` in the [build] section of /etc/wcl.conf.

### Prefer source builds (1.1.7)

Set this in the existing `[pkg]` section of `/etc/wcl.conf` and check it with
`fertege --config`.

```ini
[pkg]
use.src = true
```

With this setting, `fertege -a cava` and `fertege -au` try local builds for
each package and its required dependencies. If a recipe is missing or the
build fails, enter `y` to install that package from the binary repository
and continue. Enter, `n`, or EOF stops the operation. Earlier installations
remain in place. The fallback needs its own confirmation even with `-y` or
`auto_confirm`. Source download, verification and installation errors stop
the operation.

The default is `use.src = false`.

### Use binaries for one command (1.1.8)

With `use.src = true`, use `-gb` (short for `--binary`) to download and install
prebuilt packages and their required dependencies without changing the config.

```sh
sudo fertege -gb mozilla-firefox
sudo fertege -a -gb mozilla-firefox
sudo fertege -au -gb
```

The first two commands are equivalent. The last updates all packages using
binaries. Both flags conflict with `-src` and `--build-only`.

### Require source builds

With `-a -src` or `-src <pkg>`, Fertege first builds missing and outdated
dependencies from source, then builds the requested packages. Current
dependencies are reused. If any recipe is missing, installation stops
before making changes. With `-au -src`, every package in the update plan
requires a source recipe. Missing recipes block dependent updates and
produce a nonzero exit status. An unsuccessful build stops the transaction.
Previously installed updates remain in place. Use `--build-only` to keep
the resulting TXZ files in the current directory without installing them.
