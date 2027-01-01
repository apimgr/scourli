package database

import (
	"context"
	"errors"
	"fmt"
)

type migrationStep struct {
	Version string
	Run     func(context.Context, *DatabaseManager) error
}

var migrationSteps = []migrationStep{}

func runMigrations(ctx context.Context, dm *DatabaseManager, installedVersion string, steps []migrationStep) error {
	if len(steps) == 0 {
		return nil
	}
	if dm == nil || dm.ServerDB() == nil {
		return errors.New("server database is unavailable")
	}
	return runMigrationSteps(ctx, installedVersion, steps, func(step migrationStep) error {
		if err := step.Run(ctx, dm); err != nil {
			return err
		}
		return recordSpecVersion(ctx, dm, step.Version)
	})
}

func runMigrationSteps(
	ctx context.Context,
	installedVersion string,
	steps []migrationStep,
	apply func(migrationStep) error,
) error {
	if len(steps) == 0 {
		return nil
	}
	if installedVersion != "" && !validMigrationVersion(installedVersion) {
		return fmt.Errorf("invalid installed specification version %q", installedVersion)
	}
	if apply == nil {
		return errors.New("migration step runner is unavailable")
	}
	previousVersion := ""
	for _, step := range steps {
		if !validMigrationVersion(step.Version) {
			return fmt.Errorf("invalid migration specification version %q", step.Version)
		}
		if previousVersion != "" && step.Version <= previousVersion {
			return errors.New("migration steps must be ordered by increasing specification version")
		}
		if step.Run == nil {
			return fmt.Errorf("migration step %s has no implementation", step.Version)
		}
		previousVersion = step.Version
		if step.Version <= installedVersion {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := apply(step); err != nil {
			return fmt.Errorf("migration step %s: %w", step.Version, err)
		}
	}
	return nil
}

func validMigrationVersion(version string) bool {
	if len(version) != 12 {
		return false
	}
	for _, character := range version {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}
