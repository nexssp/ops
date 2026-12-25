package main

import (
	"fmt"
	"os"

	flowcli "github.com/nexssp/flow/cli"
	"github.com/nexssp/flow/native"
)

func init() {
	flowcli.SetNativeFactories(native.Bundles, native.SelftestBundlesFrom)
}

func handleFlowRun(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, `Usage: nexssops flow <path.nflow> [payload] [flags]`)
		os.Exit(2)
	}
	os.Exit(runFlowCLI(args))
}

func runFlowCLI(args []string) int {
	command := "run"
	if len(args) > 0 && args[0] == "explain" {
		command = "explain"
		args = args[1:]
	}
	return flowcli.Run(append([]string{command}, args...))
}
