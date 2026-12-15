package project

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

func (ui *TerminalUI) runWithBuildProgress(ctx context.Context, initialLabel string, operation func(context.Context) error) error {
	if !ui.interactive || ui.output == nil || os.Getenv("TERM") == "dumb" {
		ui.Info(initialLabel)
		return operation(withBuildProgressReporter(ctx, ui.Info))
	}

	frames := [...]byte{'|', '/', '-', '\\'}
	var mu sync.Mutex
	label := initialLabel
	frameIndex := 0
	drawLocked := func() {
		frame := frames[frameIndex]
		frameIndex = (frameIndex + 1) % len(frames)
		_, _ = fmt.Fprintf(ui.output, "\r%c %s", frame, safeTerminalText(label))
	}
	draw := func() {
		mu.Lock()
		defer mu.Unlock()
		drawLocked()
	}
	update := func(nextLabel string) {
		mu.Lock()
		defer mu.Unlock()
		label = nextLabel
		drawLocked()
	}
	draw()

	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				draw()
			}
		}
	}()

	defer func() {
		close(stop)
		<-stopped
		mu.Lock()
		_, _ = fmt.Fprintln(ui.output, "\r\x1b[2K")
		mu.Unlock()
	}()
	return operation(withBuildProgressReporter(ctx, update))
}
