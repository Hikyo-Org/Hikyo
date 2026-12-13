package authn

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// InstanceStepUp is the persisted DEC-24 posture: whether instance-admin
// authority needs a factor hikyo verifies itself.
type InstanceStepUp struct {
	Required bool
}

const (
	instanceStepUpRequired = "required"
	instanceStepUpCompat   = "compat"
)

func (r *Resolver) InstanceStepUp(ctx context.Context) (InstanceStepUp, error) {
	var mode string
	var err error
	if r.sq != nil {
		mode, err = r.sq.GetInstanceStepUp(ctx)
	} else {
		mode, err = r.pg.GetInstanceStepUp(ctx)
	}
	if err != nil {
		return InstanceStepUp{}, err
	}
	if mode != instanceStepUpRequired && mode != instanceStepUpCompat {
		return InstanceStepUp{}, fmt.Errorf("authn: unknown instance step-up mode %q", mode)
	}
	return InstanceStepUp{Required: mode == instanceStepUpRequired}, nil
}

func (r *Resolver) SetInstanceStepUp(ctx context.Context, p InstanceStepUp) error {
	mode := instanceStepUpCompat
	if p.Required {
		mode = instanceStepUpRequired
	}
	if r.sq != nil {
		return r.sq.SetInstanceStepUp(ctx, mode)
	}
	return r.pg.SetInstanceStepUp(ctx, mode)
}

// StampSessionStepUp records that this session has just presented a factor
// that satisfies the step-up.
func (r *Resolver) StampSessionStepUp(ctx context.Context, id string, at time.Time) error {
	if r.sq != nil {
		return r.sq.StampSessionStepUp(ctx, sqlitegen.StampSessionStepUpParams{
			SteppedUpAt: sql.NullString{String: encodeTime(at), Valid: true}, ID: id,
		})
	}
	return r.pg.StampSessionStepUp(ctx, pggen.StampSessionStepUpParams{SteppedUpAt: pgTimestamp(at), ID: id})
}

func (r *Resolver) InstanceAdminsWithTOTP(ctx context.Context) (int64, error) {
	if r.sq != nil {
		return r.sq.CountInstanceAdminsWithTOTP(ctx)
	}
	return r.pg.CountInstanceAdminsWithTOTP(ctx)
}

// InstanceAdminPasskeys returns the COSE public keys of the usable passkeys
// instance administrators hold.
func (r *Resolver) InstanceAdminPasskeys(ctx context.Context) ([][]byte, error) {
	var keys [][]byte
	if r.sq != nil {
		rows, err := r.sq.ListInstanceAdminPasskeys(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			keys = append(keys, row.PublicKey)
		}
		return keys, nil
	}
	rows, err := r.pg.ListInstanceAdminPasskeys(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		keys = append(keys, row.PublicKey)
	}
	return keys, nil
}
