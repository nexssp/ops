package project

import (
	"context"
	"fmt"
	"io"
	"os/exec"
)

// RunNativeMenu launches the project-owned operations menu as an argument array.
// It inherits no shell and streams its interaction directly to the caller.
func RunNativeMenu(ctx context.Context, project ProjectContext, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := project.Validate(); err != nil {
		return err
	}
	if project.Manifest.OPS.NativeMenu == nil {
		return fmt.Errorf("project has no native operations menu configured")
	}
	if stdin == nil || stdout == nil || stderr == nil {
		return fmt.Errorf("native operations menu requires input and output streams")
	}

	arguments := project.Manifest.OPS.NativeMenu.Run
	command := exec.CommandContext(ctx, arguments[0], arguments[1:]...)
	command.Dir = project.Dir
	command.Stdin = stdin
	command.Stdout = stdout
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("native operations menu failed: %w", err)
	}
	return nil
}
