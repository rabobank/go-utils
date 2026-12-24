### go-utils

A collection of command-line utilities in one Go module.

Build and run from the repository root:

```sh
go build -o go-utils .
./go-utils <command> [arguments]
```

Run `./go-utils --help` for the list of commands. For example:

```sh
./go-utils apprestager -help
./go-utils serviceusage --json
./go-utils appgwrewrites < rules.json
```

Each command's configuration and behavior are documented in its subdirectory.
