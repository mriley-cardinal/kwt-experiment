package pullrequest

import (
	"context"
	"fmt"

	"go.kenn.io/kwt/internal/utils"
	"go.kenn.io/kwt/pkg/models"
)

// LinkWorkspaceBackend verifies source tracking under the repository lock. The
// callback persists only metadata; it must never create or remove a checkout.
type LinkWorkspaceBackend interface {
	WithLinkWorkspace(context.Context, string, PullRequest, func(Workspace) error) error
}

// WithLinkStore keeps ordinary associations separate from protected import
// provenance. Consumers of the import store must never treat a link as trust
// or permission to change a workspace's session policy.
func (s *Service) WithLinkStore(store Store) *Service {
	s.links = store
	return s
}

// Link associates a PR with a verified existing checkout without changing Git
// refs, push configuration, files, or terminal sessions. Lock order is project
// fence (caller), import store, link store, repository scope.
func (s *Service) Link(ctx context.Context, project Project, selector, path string) (result ImportResult, err error) {
	repository, err := RepositoryFromProject(project)
	if err != nil {
		return result, err
	}
	project.Identity = repository.Identity
	number, err := ParseSelector(selector, repository.Identity)
	if err != nil {
		return result, err
	}
	pr, err := s.provider.Get(ctx, repository, number)
	if err != nil {
		return result, err
	}
	if !EqualRepositoryIdentity(pr.Repository.Identity, repository.Identity) {
		return result, NewError(CodeRepositoryMismatch, "pull request belongs to a different repository", false, nil)
	}
	backend, ok := s.backend.(LinkWorkspaceBackend)
	if !ok || s.links == nil {
		return result, NewError(CodeWorkspaceCreation, "workspace linking is unavailable", false, nil)
	}
	pr.Source.IsFork = !EqualRepositoryIdentity(pr.Source.Repository.Identity, pr.Repository.Identity)
	err = s.store.Update(ctx, func(imports map[string]Provenance) error {
		workspaces, listErr := s.backend.ListWorkspaces(ctx)
		if listErr != nil {
			return listErr
		}
		paths := workspacePaths(workspaces)
		if _, record, found := s.findProvenance(imports, pr); found {
			if _, live := matchingProvenanceWorkspace(paths, record); live {
				return NewError(CodeConflict, "pull request already has a protected import", false, nil)
			}
		}
		for _, record := range imports {
			if utils.CanonicalPath(record.Workspace.Path) == utils.CanonicalPath(path) {
				if _, live := matchingProvenanceWorkspace(paths, record); live {
					return NewError(CodeConflict, "workspace already has protected import provenance", false, nil)
				}
			}
		}
		return s.links.Update(ctx, func(records map[string]Provenance) error {
			return backend.WithLinkWorkspace(ctx, path, pr, func(ws Workspace) error {
				if ws.Generation == "" {
					return NewError(CodeConflict, "workspace has no durable generation", false, nil)
				}
				alreadyLinked := false
				if key, record, found := s.findProvenance(records, pr); found {
					if !s.sameProjectClone(record, project) {
						return NewError(CodeConflict, "pull request is linked in a different project clone", false, nil)
					}
					if live, exists := matchingLinkedWorkspace(paths, record); exists && utils.CanonicalPath(live.Path) != utils.CanonicalPath(ws.Path) {
						return NewError(CodeConflict, "pull request is already linked to another worktree", false, nil)
					}
					alreadyLinked = record.Workspace.Generation == ws.Generation &&
						utils.CanonicalPath(record.Workspace.Path) == utils.CanonicalPath(ws.Path) &&
						s.provenanceSourceMatches(record, pr)
					delete(records, key)
				}
				for _, record := range records {
					if utils.CanonicalPath(record.Workspace.Path) == utils.CanonicalPath(ws.Path) && record.Workspace.Generation == ws.Generation {
						return NewError(CodeConflict, "workspace is already linked to another pull request", false, nil)
					}
				}
				records[pr.ID] = Provenance{PullRequestID: pr.ID, Provider: pr.Provider, Repository: pr.Repository.Identity,
					RepositoryAliases: s.mergedRepositoryAliases(Provenance{Repository: pr.Repository.Identity}),
					Number:            pr.Number, URL: pr.URL, HeadSHA: pr.HeadSHA, SourceRepo: pr.Source.Repository.Identity,
					SourceBranch: pr.Source.Name, Project: project, Workspace: ws}
				result = linkedResult(pr, project, ws)
				if !alreadyLinked {
					result.Status = LinkCreated
				}
				return nil
			})
		})
	})
	if err != nil {
		return ImportResult{}, AsError(err, CodeWorkspaceCreation, "failed to link pull request")
	}
	return result, nil
}

func workspacePaths(workspaces []Workspace) map[string]Workspace {
	paths := make(map[string]Workspace, len(workspaces))
	for _, ws := range workspaces {
		paths[utils.CanonicalPath(ws.Path)] = ws
	}
	return paths
}

func matchingLinkedWorkspace(paths map[string]Workspace, record Provenance) (Workspace, bool) {
	ws, ok := paths[utils.CanonicalPath(record.Workspace.Path)]
	// PR discovery does not resolve ordinary runtime endpoints. Callers open
	// these workspaces through the normal workspace command, never PR attach.
	ws.TmuxAttachMode = models.TmuxAttachNone
	return ws, ok && record.Workspace.Generation != "" && ws.Generation == record.Workspace.Generation && ws.Branch == record.Workspace.Branch
}

func linkedResult(pr PullRequest, project Project, ws Workspace) ImportResult {
	ws.TmuxAttachMode = models.TmuxAttachNone
	result := ImportResult{Status: ImportLinked, PullRequest: pr, Project: project, Workspace: ws}
	result.PullRequest.Linked = true
	result.PullRequest.Workspace = &result.Workspace
	return result
}

func (s *Service) linkedWorkspace(ctx context.Context, project Project, pr PullRequest, paths map[string]Workspace) (ws Workspace, found bool, err error) {
	if s.links == nil {
		return ws, false, nil
	}
	err = s.links.View(ctx, func(records map[string]Provenance) error {
		_, record, ok := s.findProvenance(records, pr)
		if ok && s.sameProjectClone(record, project) && s.provenanceSourceMatches(record, pr) {
			ws, found = matchingLinkedWorkspace(paths, record)
		}
		return nil
	})
	if err != nil {
		return Workspace{}, false, fmt.Errorf("read pull-request links: %w", err)
	}
	return ws, found, nil
}
