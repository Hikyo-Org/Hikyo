package service

import (
	"context"
	"errors"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// nameRefusedEnvironment puts the environment's name where a publish refusal
// carries its id, for a caller whose environment listing would show it. Anyone
// else, and any other error, keeps what resolvePublish said.
func nameRefusedEnvironment(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity,
	scope domain.Scope, refusal error) error {
	var detail *detailErr
	id := "environment " + string(scope.Env)
	if !errors.As(refusal, &detail) || !errors.Is(refusal, domain.ErrInvalid) || !strings.Contains(detail.detail, id) {
		return refusal
	}
	project := domain.Scope{Org: scope.Org, Project: scope.Project}
	// Asked first: it records no denial, so the Authorize below cannot either.
	visible, err := az.CallerMayListEnvironment(ctx, caller, project, scope.Env)
	if err != nil {
		return err
	}
	if !visible {
		return refusal
	}
	p, err := az.Authorize(ctx, caller, authz.OpEnvList, project)
	if err != nil {
		return err
	}
	environments, err := r.Environments().List(ctx, p)
	if err != nil {
		return err
	}
	for _, env := range environments {
		if env.ID == string(scope.Env) {
			return invalidDetail("%s", strings.ReplaceAll(detail.detail, id, "environment "+env.Name))
		}
	}
	return refusal
}
