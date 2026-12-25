# wcl-pkg

Static Go package manager (`CGO_ENABLED=0`) for **White Cat Linux** backed by [https://pkg.ptzcats.ru/](https://pkg.ptzcats.ru/).

## Build

```sh
CGO_ENABLED=0 go build -ldflags="-s -w" -o wcl-pkg .
```

## Usage

```sh
sudo wcl-pkg sync
wcl-pkg -l [--installed]
wcl-pkg -s <query>
wcl-pkg -i <pkg>
sudo wcl-pkg -a [-y] <pkg>...
sudo wcl-pkg -au [-y] [pkg...|all]
sudo wcl-pkg -r [-y] <pkg>...
sudo wcl-pkg -rs [-y] <pkg>...
wcl-pkg --config
sudo wcl-pkg --init-config
sudo wcl-pkg edit
sudo wcl-pkg apply [--dry-run] [--no-pkg] [-y]
```

## Global Configuration (`/etc/wcl.conf`)

On the first root invocation, `wcl-pkg` automatically detects the current system
and generates `/etc/wcl.conf` if it does not exist yet (see [wcl.conf.example](wcl.conf.example)).
System settings (`hostname`, `timezone`, `locale`, `su = sudo|doas|both`, `wm = dwm|xfce|kde|gnome|...`,
`zram`, `packages`, etc.) are applied live via `sudo wcl-pkg apply` or `sudo make-wcl apply`.

Use `wcl-pkg -s lsd` to search and `sudo wcl-pkg -a lsd` to install.
The named commands remain available for scripts.

## Updates and dependency repair

Starting with 1.0.2, use `-au` to update packages. To upgrade an older client, run `sudo wcl-pkg update wcl-pkg` first.

`sudo wcl-pkg -au` checks the complete dependency graph of installed packages,
even when their versions are unchanged. Use `sudo wcl-pkg -au xorg-server`
to limit the check to one package and its dependencies. Empty installation
records are scheduled for reinstallation. Archives are downloaded and verified
before installation starts. This does not verify individual installed files.

## License

BSD-2-Clause — see [LICENSE](LICENSE).
