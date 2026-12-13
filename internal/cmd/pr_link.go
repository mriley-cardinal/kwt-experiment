package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	kwt "go.kenn.io/kwt"
	"go.kenn.io/kwt/internal/config"
	"go.kenn.io/kwt/internal/pullrequest"
)

var prLinkCmd = &cobra.Command{
	Use:   "link <pull-request> [workspace-path]",
	Short: "Associate a pull request with an existing ordinary worktree",
	Long: "Link a pull request to an existing worktree (defaults to the current directory).\n\n" +
		"The worktree must track the PR source repository and branch. Linking preserves\n" +
		"files, local commits, push configuration, and ordinary kwt open/session behavior.\n" +
		"It does not import, fetch, check out, or run setup commands.",
	Args: prLinkArgs,
	RunE: withGracefulSignals(runPRLink),
}

func init() { prCmd.AddCommand(prLinkCmd) }

func prLinkArgs(cmd *cobra.Command, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return prExactArgs(1)(cmd, args)
	}
	return nil
}

func runPRLink(cmd *cobra.Command, args []string) error {
	if err := prLinkArgs(cmd, args); err != nil {
		return err
	}
	number, err := pullrequest.ParseSelectorNumber(args[0])
	if err != nil {
		return writePRError(cmd, err)
	}
	var path string
	if len(args) == 2 {
		path, err = filepath.Abs(args[1])
	} else {
		path, err = os.Getwd()
	}
	if err != nil {
		return writePRError(cmd, err)
	}
	project, err := preparePRProject()
	if err != nil {
		return writePRError(cmd, err)
	}
	registeredIdentity := project.Identity
	ctx := commandContext(cmd)
	svc, _, project, err := preparePRService(ctx, project)
	if err != nil {
		return writePRError(cmd, err)
	}
	if _, err := pullrequest.ParseSelector(args[0], registeredIdentity); err != nil {
		if _, resolvedErr := pullrequest.ParseSelector(args[0], project.Identity); resolvedErr != nil {
			return writePRError(cmd, resolvedErr)
		}
	}
	linker, ok := svc.(interface {
		Link(context.Context, pullrequest.Project, string, string) (pullrequest.ImportResult, error)
	})
	if !ok {
		return writePRError(cmd, pullrequest.NewError(pullrequest.CodeWorkspaceCreation, "workspace linking is unavailable", false, nil))
	}
	home, err := config.CanonicalHome()
	if err != nil {
		return writePRError(cmd, err)
	}
	expansion, err := kwt.CaptureExpansionContext()
	if err != nil {
		return writePRError(cmd, err)
	}
	guard, err := observeRequiredGuardedProjectOperation(ctx, home, project.Path, expansion, registeredIdentity, project.Identity)
	if err != nil {
		return writePRError(cmd, err)
	}
	var result pullrequest.ImportResult
	err = guard.run(ctx, func() error {
		var linkErr error
		result, linkErr = linker.Link(ctx, project, fmt.Sprintf("%d", number), path)
		return linkErr
	})
	if err != nil {
		return writePRError(cmd, err)
	}
	return writePRJSON(cmd, result)
}
