package server

import (
	"context"
	"io"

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
	if err := a.call(ctx, a.downloadReady); err != nil {
		return err
	}
	return m.options.Backups.Download(ctx, server, backup, jti, out, header, abort)
}
