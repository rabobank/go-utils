package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/rabobank/go-utils/appcleaner"
	"github.com/rabobank/go-utils/appgwrewrites"
	"github.com/rabobank/go-utils/apprestager"
	"github.com/rabobank/go-utils/buildpackusage"
	"github.com/rabobank/go-utils/hzmapcleaner"
	"github.com/rabobank/go-utils/memndisktrimmer"
	"github.com/rabobank/go-utils/orphanroutepolicycleaner"
	"github.com/rabobank/go-utils/proxy2nexus"
	"github.com/rabobank/go-utils/serviceinstancecleaner"
	"github.com/rabobank/go-utils/serviceusage"
	"github.com/rabobank/go-utils/snapshotchecker"
	"github.com/rabobank/go-utils/uaausercleaner"
)

var commands = map[string]func(){
	"appcleaner":               appcleaner.Run,
	"appgwrewrites":            appgwrewrites.Run,
	"apprestager":              apprestager.Run,
	"buildpackusage":           buildpackusage.Run,
	"hzmapcleaner":             hzmapcleaner.Run,
	"memndisktrimmer":          memndisktrimmer.Run,
	"orphanroutepolicycleaner": orphanroutepolicycleaner.Run,
	"proxy2nexus":              proxy2nexus.Run,
	"serviceinstancecleaner":   serviceinstancecleaner.Run,
	"serviceusage":             serviceusage.Run,
	"snapshotchecker":          snapshotchecker.Run,
	"uaausercleaner":           uaausercleaner.Run,
}

func usage() {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	_, _ = fmt.Fprintln(os.Stderr, "Usage: go-utils <command> [arguments]")
	_, _ = fmt.Fprintf(os.Stderr, "Commands: %s\n", strings.Join(names, ", "))
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	if os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		usage()
		return
	}
	run, ok := commands[os.Args[1]]
	if !ok {
		_, _ = fmt.Fprintf(os.Stderr, "Unknown command: %s\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	os.Args = os.Args[1:]
	run()
}
