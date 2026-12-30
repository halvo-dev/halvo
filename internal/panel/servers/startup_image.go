package servers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The images of a server for the compatible client API (SPEC-0016 C68, C73;
// TASK-0531). Its clients choose an image by its reference and with
// server.startup.image alone. The native routes know only the label and keep
// asking for server.startup.update.

// ClientImages returns the images among which a user of the server chooses,
// in the order of the egg. It needs server.startup.read.
func (s *Service) ClientImages(ctx context.Context, subj authz.Subject, serverID string) ([]format.Image, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return nil, err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerStartupRead); err != nil {
		return nil, err
	}
	var out []format.Image
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		def, err := s.currentDefinition(ctx, tx, srv)
		out = slices.Clone(def.Images)
		return err
	})
	return out, err
}

// UpdateClientImage changes the image of a server to the one of its egg with
// this reference, and nothing else. It needs server.startup.image and takes a
// place in the rate of the startup changes. Everything else is the rule of
// UpdateClientStartup: a custom image of an administrator stays.
func (s *Service) UpdateClientImage(ctx context.Context, subj authz.Subject, serverID, reference string) error {
	need := []permissions.Permission{permissions.ServerStartupImage}
	if err := s.admitClientStartup(ctx, subj, serverID, need); err != nil {
		return err
	}
	_, err := s.updateClientStartup(ctx, subj, serverID, need, func(def format.Definition) (ClientStartupInput, error) {
		i := slices.IndexFunc(def.Images, func(im format.Image) bool { return im.Ref == reference })
		if i < 0 {
			return ClientStartupInput{}, problem.Validation(problem.Field("/image_label", apierrors.ValidationFailed))
		}
		return ClientStartupInput{ImageLabel: &def.Images[i].Label}, nil
	})
	return err
}
