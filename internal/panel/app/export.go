package app

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// exportSources wires the module sections of the account export
// (TASK-0148 FT-P1): the servers and memberships from authz.Subusers, the
// account activity from the activity reader (its listAccountActivity
// projection) and the uploaded picture from the avatars (TASK-0548).
//
// auth.users.last_sign_in_at has no field of its own in the export. The activity
// has the sign-ins, with their time and address: auth:login for every method and
// auth:recovery.redeem for a recovery ticket. The column says more only about
// somebody who has not signed in for longer than the activity is kept.
func (a *App) exportSources(pool *pgxpool.Pool, reader *activity.Reader) authhttp.ExportSources {
	return authhttp.ExportSources{
		Servers: func(ctx context.Context, dbtx db.DBTX, userID string, limit int) ([]openapi.AccountExportServer, bool, error) {
			if dbtx == nil {
				dbtx = pool
			}
			list, more, err := a.Subusers.ExportServers(ctx, dbtx, userID, limit)
			if err != nil {
				return nil, false, err
			}
			out := make([]openapi.AccountExportServer, 0, len(list))
			for _, s := range list {
				e := openapi.AccountExportServer{ServerId: s.ServerID, Name: s.Name, Role: openapi.AccountExportServerRole(s.Role), CreatedAt: s.CreatedAt.UTC()}
				if s.Role == "subuser" {
					perms := append([]openapi.Permission{}, s.Permissions...)
					e.Permissions = &perms
				}
				out = append(out, e)
			}
			return out, more, nil
		},
		Activity: func(ctx context.Context, sub authz.Subject, limit int) ([]openapi.ActivityEvent, bool, error) {
			return reader.AccountExport(ctx, sub, limit)
		},
		Avatar: func(ctx context.Context, userID string) (*openapi.AccountExportAvatar, error) {
			picture, ok, err := a.Avatars.Stored(ctx, userID)
			if err != nil || !ok {
				return nil, err
			}
			out := openapi.AccountExportAvatar{
				ContentType: openapi.AccountExportAvatarPng, Width: picture.Width, Height: picture.Height, UpdatedAt: picture.UpdatedAt.UTC(),
			}
			out.Data.InitFromBytes(picture.PNG, "avatar.png")
			return &out, nil
		},
	}
}
