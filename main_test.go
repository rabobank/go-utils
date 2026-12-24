package main

import (
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCLIHelperProcess(t *testing.T) {
	if os.Getenv("GO_UTILS_TEST_PROCESS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"go-utils"}, os.Args[i+1:]...)
			flag.CommandLine = flag.NewFlagSet("go-utils", flag.ExitOnError)
			main()
			os.Exit(0)
		}
	}
	t.Fatal("missing argument separator")
}

func TestCLI(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		stdin      string
		wantOutput string
		exitCode   int
	}{
		{name: "missing command", wantOutput: "Usage: go-utils <command>", exitCode: 2},
		{name: "unknown command", args: []string{"unknown"}, wantOutput: "Unknown command: unknown", exitCode: 2},
		{name: "help", args: []string{"--help"}, wantOutput: "proxy2nexus"},
		{name: "appcleaner", args: []string{"appcleaner"}, wantOutput: "CF_API_ADDR", exitCode: 1},
		{name: "apprestager flags", args: []string{"apprestager", "-help"}, wantOutput: "-buildpack-version"},
		{name: "buildpackusage", args: []string{"buildpackusage"}, wantOutput: "CF_API_ADDR", exitCode: 8},
		{name: "hzmapcleaner", args: []string{"hzmapcleaner"}, wantOutput: "HZ_CLUSTERADDR", exitCode: 8},
		{name: "memndisktrimmer", args: []string{"memndisktrimmer"}, wantOutput: "CF_API_ADDR", exitCode: 8},
		{name: "orphanroutepolicycleaner", args: []string{"orphanroutepolicycleaner"}, wantOutput: "CF_API_ADDR", exitCode: 8},
		{name: "proxy2nexus", args: []string{"proxy2nexus"}, wantOutput: "FORWARD_TO_HOST", exitCode: 1},
		{name: "serviceinstancecleaner", args: []string{"serviceinstancecleaner"}, wantOutput: "CF_API_ADDR", exitCode: 1},
		{name: "serviceusage flags", args: []string{"serviceusage", "--help"}, wantOutput: "-json"},
		{name: "snapshotchecker", args: []string{"snapshotchecker"}, wantOutput: "ORGS_SPACES_REPO_PATH", exitCode: 1},
		{name: "uaausercleaner", args: []string{"uaausercleaner"}, wantOutput: "UAA_API_ADDR", exitCode: 8},
		{name: "stdin command", args: []string{"appgwrewrites"}, stdin: `[{"ruleSequence":5,"conditions":[{"pattern":"example.com"}],"actionSet":{"requestHeaderConfigurations":[{"headerName":"Host","headerValue":"target.example"}]}}]`, wantOutput: "target.example"},
		{name: "command failure", args: []string{"appgwrewrites"}, stdin: "invalid", wantOutput: "invalid character", exitCode: 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"-test.run=^TestCLIHelperProcess$", "--"}, tt.args...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = []string{"GO_UTILS_TEST_PROCESS=1"}
			cmd.Stdin = strings.NewReader(tt.stdin)
			output, err := cmd.CombinedOutput()
			exitCode := 0
			if err != nil {
				if exitErr, ok := err.(*exec.ExitError); ok {
					exitCode = exitErr.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if exitCode != tt.exitCode {
				t.Fatalf("exit code = %d, want %d; output: %s", exitCode, tt.exitCode, output)
			}
			if !strings.Contains(string(output), tt.wantOutput) {
				t.Fatalf("output %q does not contain %q", output, tt.wantOutput)
			}
		})
	}
}
