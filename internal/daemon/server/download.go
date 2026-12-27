package server

import (
	"context"
	"io"

	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

func (a *actor) downloadReady() error {
	if a.manager.options.Backups == nil {
		return runtime.Failure("not_found")
	}
	if a.deleting {
		return runtime.Failure("not_found")
	}
	if !a.record.VolumeReady || !a.record.DataDir {
		return runtime.Failure("backup_wrong_node")
	}
	previous := a.spec
	a.spec = nil
	if err := a.loadSpec(0); err != nil {
		a.spec = previous
		return err
	}
	if a.spec.GetSuspended() {
		return runtime.Failure("server_suspended")
	}
	if len(a.open("restore")) > 0 {
		return runtime.Failure("server_restoring")
	}
	return a.restoreRefusal("download")
}

func (a *actor) acceptDownload(req request) error {
	if err := a.downloadReady(); err != nil {
		return reject(req, err)
	}
	message, err := a.manager.options.Backups.PrepareDownload(req.ctx, req.command)
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: message}
	return nil
}

// Download checks current lifecycle state on the owning actor before consuming
// the in-memory grant. Deletion's download fence closes the check/use race.
func (m *Manager) Download(ctx context.Context, server, backup, jti string, out io.Writer, header func(string), abort func()) error {
	if err := m.downloadReady(ctx, server); err != nil {
		return err
	}
	return m.options.Backups.Download(ctx, server, backup, jti, out, header, abort)
}

// ExchangeExport consumes the token of a resumable download under the same
// lifecycle check as a stream (SPEC-0006 D124); a nil export is a streamed one.
func (m *Manager) ExchangeExport(ctx context.Context, server, backupID, jti string) (*backup.Export, func(), error) {
	if err := m.downloadReady(ctx, server); err != nil {
		return nil, nil, err
	}
	return m.options.Backups.ExchangeExport(server, backupID, jti)
}

// OpenExport opens the export of a download session. The session ended with
// every revocation, and deleting the server removed its exports.
func (m *Manager) OpenExport(id string) (backup.ExportReader, error) {
	if m.options.Backups == nil {
		return nil, runtime.Failure("not_found")
	}
	return m.options.Backups.OpenExport(id)
}

func (m *Manager) downloadReady(ctx context.Context, server string) error {
	m.mu.Lock()
	a := m.actors[server]
	if a != nil {
		a.references++
	}
	m.mu.Unlock()
	if a == nil {
		return runtime.Failure("not_found")
	}
	defer m.releaseActor(a)
	return a.call(ctx, a.downloadReady)
}
