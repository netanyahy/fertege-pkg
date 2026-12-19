# wcl-pkg

Static Go package manager (`CGO_ENABLED=0`) for **White Cat Linux** backed by [https://pkg.ptzcats.ru/](https://pkg.ptzcats.ru/).

## Build

```sh
CGO_ENABLED=0 go build -ldflags="-s -w" -o wcl-pkg main.go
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
```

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
