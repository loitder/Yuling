// Command ylctl is the northbound developer and operator CLI for Yuling.
package main

import (
	"os"

	"github.com/loitder/yuling/internal/ylctl/cmd"
	cmdutil "github.com/loitder/yuling/internal/ylctl/cmd/util"
)

func main() {
	command := cmd.NewDefaultYlctlCommand()
	if err := command.Execute(); err != nil {
		os.Exit(cmdutil.HandleError(command.ErrOrStderr(), err))
	}
}
