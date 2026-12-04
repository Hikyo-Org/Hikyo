package authn

import (
	"context"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// InstanceStepUp is the persisted DEC-24 posture: whether instance-admin
// authority needs a Hikyo-verified TOTP factor, and since when this posture has
// stood.
type InstanceStepUp struct {
	Required bool
	Since    time.Time
}

const (
	instanceStepUpRequired = "required"
	instanceStepUpCompat   = "compat"
)

func (r *Resolver) InstanceStepUp(ctx context.Context) (InstanceStepUp, error) {
	var mode string
	var since time.Time
	if r.sq != nil {
		row, err := r.sq.GetInstanceStepUp(ctx)
		if err != nil {
			return InstanceStepUp{}, err
		}
		mode = row.InstanceStepUp
		if since, err = decodeTime(row.InstanceStepUpSince); err != nil {
			return InstanceStepUp{}, err
		}
	} else {
		row, err := r.pg.GetInstanceStepUp(ctx)
		if err != nil {
			return InstanceStepUp{}, err
		}
		mode, since = row.InstanceStepUp, row.InstanceStepUpSince.Time
	}
	if mode != instanceStepUpRequired && mode != instanceStepUpCompat {
		return InstanceStepUp{}, fmt.Errorf("authn: unknown instance step-up mode %q", mode)
	}
	return InstanceStepUp{Required: mode == instanceStepUpRequired, Since: since.UTC()}, nil
}

func (r *Resolver) SetInstanceStepUp(ctx context.Context, p InstanceStepUp) error {
	mode := instanceStepUpCompat
	if p.Required {
		mode = instanceStepUpRequired
	}
	if r.sq != nil {
		return r.sq.SetInstanceStepUp(ctx, sqlitegen.SetInstanceStepUpParams{
			InstanceStepUp: mode, InstanceStepUpSince: encodeTime(p.Since),
		})
	}
	return r.pg.SetInstanceStepUp(ctx, pggen.SetInstanceStepUpParams{
		InstanceStepUp: mode, InstanceStepUpSince: pgTimestamp(p.Since),
	})
}

func (r *Resolver) InstanceAdminsWithTOTP(ctx context.Context) (int64, error) {
	if r.sq != nil {
		return r.sq.CountInstanceAdminsWithTOTP(ctx)
	}
	return r.pg.CountInstanceAdminsWithTOTP(ctx)
}
