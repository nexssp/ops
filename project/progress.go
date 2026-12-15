package project

import "context"

type buildProgressReporterKey struct{}

type buildProgressUI interface {
	runWithBuildProgress(context.Context, string, func(context.Context) error) error
}

func runBuildWithProgress(ctx context.Context, ui SetupUI, initialLabel string, operation func(context.Context) error) error {
	if progressUI, ok := ui.(buildProgressUI); ok {
		return progressUI.runWithBuildProgress(ctx, initialLabel, operation)
	}
	ui.Info(initialLabel)
	return operation(withBuildProgressReporter(ctx, ui.Info))
}

func withBuildProgressReporter(ctx context.Context, reporter func(string)) context.Context {
	return context.WithValue(ctx, buildProgressReporterKey{}, reporter)
}

func reportBuildProgress(ctx context.Context, message string) {
	reporter, ok := ctx.Value(buildProgressReporterKey{}).(func(string))
	if ok {
		reporter(message)
	}
}
